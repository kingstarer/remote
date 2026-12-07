package client

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"remote/internal/proto"
)

// transferTimeout bounds one upload or download end to end.
const transferTimeout = 10 * time.Minute

// transferChunk is the copy buffer for a download: one owned buffer for the
// whole file, the size the server sends in.
const transferChunk = 256 << 10

// digestHeader carries the server's SHA-256 of a download, as a trailer (or, on
// servers from before streaming, as a header).
const digestHeader = "X-Rmt-Sha256"

// errNoStreamEndpoint means the server predates /fs/upload-stream.
var errNoStreamEndpoint = errors.New("server has no streaming upload endpoint")

// Upload sends a local file to a remote path without holding it in memory.
//
// The file is read twice: once to hash it, then again as the request body. The
// signature covers that digest, so the server authenticates before reading the
// body and refuses any body that does not hash to it — which includes the file
// changing between the two passes. A remoted from before the streaming endpoint
// answers 404, and the upload falls back to the buffered /fs/upload.
func (c *Client) Upload(s Session, localPath, remotePath string) error {
	d, err := hashFile(localPath)
	if err != nil {
		return err
	}
	rb, err := c.postFile(s, "/fs/upload-stream?path="+url.QueryEscape(remotePath), localPath, d)
	if errors.Is(err, errNoStreamEndpoint) {
		return c.uploadBuffered(s, localPath, remotePath)
	}
	if err != nil {
		return err
	}
	return checkUploadReply(rb, d.sha256)
}

// fileDigest is what a streamed send declares about a file before sending it.
type fileDigest struct {
	sha256 string // signed in place of the body
	crc32  uint32 // checkin's integrity check
	size   int64
}

func hashFile(path string) (fileDigest, error) {
	f, err := os.Open(path)
	if err != nil {
		return fileDigest{}, err
	}
	defer f.Close()
	sh, ch := sha256.New(), crc32.NewIEEE()
	n, err := io.Copy(io.MultiWriter(sh, ch), f)
	if err != nil {
		return fileDigest{}, err
	}
	return fileDigest{sha256: hex.EncodeToString(sh.Sum(nil)), crc32: ch.Sum32(), size: n}, nil
}

// postFile streams the file at localPath as the body of a POST to path, signed
// over d.sha256, and returns the 2xx reply. errNoStreamEndpoint means the server
// has no such route; any other refusal comes back as statusError's error.
func (c *Client) postFile(s Session, path, localPath string, d fileDigest) ([]byte, error) {
	f, err := os.Open(localPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	req, err := c.signRequestSum(s, http.MethodPost, path, f, d.sha256)
	if err != nil {
		return nil, err
	}
	size, sum := d.size, d.sha256
	// A zero length with a non-nil body means "unknown" to net/http, so an empty
	// file must say it has no body at all.
	if size == 0 {
		req.Body = http.NoBody
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set(proto.HdrBodySha256, sum)
	// The server decides from headers alone and turns a request away (expired
	// token, paused, or a 404 from an old server) without reading its body.
	// Waiting for 100 Continue lets that reply arrive before the file is sent,
	// instead of after it, or as a write error on a connection already closed.
	req.Header.Set("Expect", "100-continue")
	c.hc.Timeout = transferTimeout
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	rb, err := readBody(resp)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound && !isErrorReply(rb) {
		return nil, errNoStreamEndpoint
	}
	if resp.StatusCode/100 != 2 {
		return nil, statusError(resp, rb)
	}
	return rb, nil
}

// uploadBuffered is the upload for servers without /fs/upload-stream: the whole
// file travels in memory, as the body the signature is computed over.
func (c *Client) uploadBuffered(s Session, localPath, remotePath string) error {
	data, err := os.ReadFile(localPath)
	if err != nil {
		return err
	}
	rb, _, err := c.doToken(s, http.MethodPost, "/fs/upload?path="+url.QueryEscape(remotePath), data, transferTimeout)
	if err != nil {
		return err
	}
	return checkUploadReply(rb, proto.BodySum(data))
}

// isErrorReply reports whether a body is remoted's JSON error shape. A 404 that
// is not one came from a mux without the route: a server too old to have it.
func isErrorReply(rb []byte) bool {
	var er proto.ErrorResponse
	return json.Unmarshal(rb, &er) == nil && er.Code != ""
}

// checkUploadReply requires the server to echo the digest of what it stored.
func checkUploadReply(rb []byte, sum string) error {
	var resp struct {
		Sha256 string `json:"sha256"`
	}
	_ = json.Unmarshal(rb, &resp)
	if resp.Sha256 != sum {
		return fmt.Errorf("integrity check failed: server hash %s != local %s", resp.Sha256, sum)
	}
	return nil
}

// Download fetches a remote file to a local path, streaming it to disk. The
// server's digest must be present and must match: it is the only evidence the
// transfer completed, and it arrives as a trailer, so it is missing exactly when
// the connection died early. The bytes land in a temp file beside the target
// and are renamed over it only once verified, so a failure leaves the previous
// file untouched rather than half-overwritten.
func (c *Client) Download(s Session, remotePath, localPath string) (int, error) {
	req, err := c.signRequest(s, http.MethodGet, "/fs/download?path="+url.QueryEscape(remotePath), nil)
	if err != nil {
		return 0, err
	}
	c.hc.Timeout = transferTimeout
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		rb, err := readBody(resp)
		if err != nil {
			return 0, err
		}
		return 0, statusError(resp, rb)
	}
	n, err := writeFileAtomic(localPath, resp.Body, func(got string) error {
		// Trailers are filled in only once the body has been read to EOF,
		// which has happened by the time the digest is checked.
		want := resp.Trailer.Get(digestHeader)
		if want == "" {
			want = resp.Header.Get(digestHeader)
		}
		return verifyDigest(want, got)
	})
	return int(n), err
}

// verifyDigest checks the server's digest against the one computed over the
// bytes received. A missing digest is a failure, not a reason to skip the
// check: without it a short body is indistinguishable from a short file.
func verifyDigest(want, got string) error {
	if want == "" {
		return fmt.Errorf("download refused: server sent no %s digest (transfer may have been cut short)", digestHeader)
	}
	if got != want {
		return fmt.Errorf("integrity check failed on download")
	}
	return nil
}

// writeFileAtomic streams src into a temp file beside path, hashing as it goes,
// and renames the temp file over path only if accept approves the hex SHA-256
// of what arrived. Every failure (read, write, rejection, rename) removes the
// temp file, so a good file already at path is never half-overwritten.
// os.Rename replaces an existing target on Windows as well, so the target is
// never deleted first.
func writeFileAtomic(path string, src io.Reader, accept func(sum string) error) (int64, error) {
	dir := filepath.Dir(path)
	if dir == "" {
		dir = "."
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp(dir, ".remote-dl-*")
	if err != nil {
		return 0, err
	}
	name := tmp.Name()
	discard := func(n int64, err error) (int64, error) {
		tmp.Close()
		os.Remove(name)
		return n, err
	}
	h := sha256.New()
	buf := make([]byte, transferChunk)
	var n int64
	for {
		k, rerr := src.Read(buf)
		if k > 0 {
			h.Write(buf[:k])
			if _, werr := tmp.Write(buf[:k]); werr != nil {
				return discard(n, werr)
			}
			n += int64(k)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return discard(n, fmt.Errorf("response body truncated after %d bytes: %w", n, rerr))
		}
	}
	if err := accept(hex.EncodeToString(h.Sum(nil))); err != nil {
		return discard(n, err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return n, err
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return n, err
	}
	return n, nil
}
