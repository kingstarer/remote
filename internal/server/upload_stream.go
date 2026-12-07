package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"remote/internal/proto"
)

// uploadChunk is the receive buffer for /fs/upload-stream: one owned buffer for
// the whole body, the same size downloads are sent in.
const uploadChunk = downloadChunk

// errDigestMismatch marks a body that arrived whole but does not hash to the
// digest the request was signed over.
var errDigestMismatch = errors.New("body does not match its signed sha256")

// bodyReadError is a failure to receive the body (the client went away, or the
// body ran past the cap), as opposed to a failure to store it.
type bodyReadError struct {
	n   int64
	err error
}

func (e *bodyReadError) Error() string {
	return fmt.Sprintf("upload body cut short after %d bytes: %v", e.n, e.err)
}

func (e *bodyReadError) Unwrap() error { return e.err }

// fsUploadStream is /fs/upload without holding the body in memory, so a transfer
// costs one buffer on the server instead of a copy of the file.
//
// It cannot sit behind guard, which reads the whole body to hash it for the
// signature. The client instead announces the digest in HdrBodySha256 and signs
// over that; the canonical string only ever carried the body's digest, so this
// is the very signature /fs/upload would carry for the same bytes. The request
// is authenticated from its headers alone, before one body byte is read, and the
// body then streams into a temp file beside the target while being hashed. Only
// a body that hashes to the signed digest is renamed into place: a tampered,
// truncated or oversized body is caught while it still sits in the temp file.
func (s *Server) fsUploadStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, proto.CodeBadRequest, "POST only")
		return
	}
	sum := r.Header.Get(proto.HdrBodySha256)
	if !isLowerHexSHA256(sum) {
		// With no well-formed digest there is nothing for a signature to cover,
		// so this gets the same opaque rejection as a bad signature.
		s.audit.logf("upload-stream DENY src=%s (missing or malformed %s)", clientIP(r), proto.HdrBodySha256)
		denied(w)
		return
	}
	if ae := s.authcheckSum(r, sum); ae != nil {
		s.replyAuthErr(w, ae)
		return
	}
	path := r.URL.Query().Get("path")
	if path == "" {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "missing path")
		return
	}
	// A declared length over the cap is refused before the transfer starts; the
	// MaxBytesReader below still holds a chunked or understated body to the cap.
	if r.ContentLength > s.cfg.MaxBodyBytes {
		s.audit.logf("upload-stream FAIL src=%s path=%q declared=%d over cap %d", clientIP(r), path, r.ContentLength, s.cfg.MaxBodyBytes)
		writeErr(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, "body too large")
		return
	}
	if dir := filepath.Dir(path); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
	}
	n, err := receiveVerified(path, http.MaxBytesReader(w, r.Body, s.cfg.MaxBodyBytes), sum)
	if err != nil {
		s.audit.logf("upload-stream FAIL src=%s path=%q bytes=%d err=%v", clientIP(r), path, n, err)
		var tooLarge *http.MaxBytesError
		var cut *bodyReadError
		switch {
		case errors.As(err, &tooLarge):
			writeErr(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, "body too large")
		case errors.Is(err, errDigestMismatch):
			writeErr(w, http.StatusBadRequest, proto.CodeIntegrity, err.Error())
		case errors.As(err, &cut):
			writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, err.Error())
		default:
			writeErr(w, http.StatusInternalServerError, proto.CodeInternal, err.Error())
		}
		return
	}
	s.audit.logf("upload src=%s path=%q bytes=%d stream=1", clientIP(r), path, n)
	writeJSON(w, http.StatusOK, map[string]any{"path": path, "bytes": n, "sha256": sum})
}

// receiveVerified streams src into a temp file beside path and renames it over
// path only if its SHA-256 equals want. Every failure removes the temp file, so
// an existing target stays exactly as it was.
func receiveVerified(path string, src io.Reader, want string) (int64, error) {
	body, err := receiveBody(filepath.Dir(path), src)
	if err != nil {
		return body.n, err
	}
	if body.sha256 != want {
		body.discard()
		return body.n, fmt.Errorf("%w: signed %s, received %s (%d bytes)", errDigestMismatch, want, body.sha256, body.n)
	}
	return body.n, body.replace(path)
}

// receivedBody is a request body streamed into a temp file beside its target,
// with the digests that decide whether it may replace the target.
type receivedBody struct {
	tmp    string
	n      int64
	sha256 string
	crc32  uint32
}

// receiveBody streams src into a new temp file in dir, hashing as it writes.
// When it fails the temp file is already gone; a read failure is reported as a
// *bodyReadError, a write failure as itself.
func receiveBody(dir string, src io.Reader) (receivedBody, error) {
	tmp, err := os.CreateTemp(dir, ".remote-tmp-*")
	if err != nil {
		return receivedBody{}, err
	}
	name := tmp.Name()
	fail := func(n int64, err error) (receivedBody, error) {
		tmp.Close()
		os.Remove(name)
		return receivedBody{n: n}, err
	}
	sh, ch := sha256.New(), crc32.NewIEEE()
	buf := make([]byte, uploadChunk)
	var n int64
	for {
		k, rerr := src.Read(buf)
		if k > 0 {
			sh.Write(buf[:k])
			ch.Write(buf[:k])
			if _, werr := tmp.Write(buf[:k]); werr != nil {
				return fail(n, werr)
			}
			n += int64(k)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fail(n, &bodyReadError{n: n, err: rerr})
		}
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return receivedBody{n: n}, err
	}
	return receivedBody{tmp: name, n: n, sha256: hex.EncodeToString(sh.Sum(nil)), crc32: ch.Sum32()}, nil
}

// discard removes the temp file of a body that will not be used.
func (b receivedBody) discard() { os.Remove(b.tmp) }

// replace renames the temp file over path, following atomicWrite's rules; a
// failed rename removes the temp file and leaves path as it was.
func (b receivedBody) replace(path string) error {
	if err := os.Rename(b.tmp, path); err != nil {
		os.Remove(b.tmp)
		return err
	}
	return nil
}

// isLowerHexSHA256 accepts exactly what proto.BodySum produces. A digest spelled
// any other way (uppercase, padded) would be a different canonical string from
// the one the body form yields, so it is refused rather than normalised.
func isLowerHexSHA256(s string) bool {
	if len(s) != 2*sha256.Size {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}
