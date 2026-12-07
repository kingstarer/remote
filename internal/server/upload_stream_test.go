package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"remote/internal/proto"
)

// countingBody records how much of the request body a handler consumed. When
// err is set it is returned in place of io.EOF, which is what a client that
// disconnects mid-upload looks like from the handler's side.
type countingBody struct {
	r    io.Reader
	read int64
	err  error
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.read += int64(n)
	if err == io.EOF && b.err != nil {
		return n, b.err
	}
	return n, err
}

func (b *countingBody) Close() error { return nil }

func digestHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// streamToken logs the fixture's client in directly, skipping the /login round
// trip that other tests already cover.
func streamToken(f *pubkeyFixture) string {
	return f.srv.auth.loginPubkey(f.srv.cfg.Clients[0], fixtureIP, time.Now(), f.cliPub).TokenId
}

// streamUploadReq signs a request the way the client does for this endpoint:
// over the announced digest, never over the body.
func streamUploadReq(f *pubkeyFixture, token, target, announced string, body io.ReadCloser) *http.Request {
	path := "/fs/upload-stream?path=" + url.QueryEscape(target)
	r := httptest.NewRequest(http.MethodPost, path, body)
	r.RemoteAddr = fixtureIP + ":50000"
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce := randHex(16)
	r.Header.Set(proto.HdrToken, token)
	r.Header.Set(proto.HdrTs, ts)
	r.Header.Set(proto.HdrNonce, nonce)
	r.Header.Set(proto.HdrBodySha256, announced)
	r.Header.Set(proto.HdrSig, proto.SignIDSum(f.cliPriv, http.MethodPost, path, ts, nonce, announced))
	return r
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var er proto.ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &er); err != nil {
		t.Fatalf("error reply is not JSON: %q", rec.Body.String())
	}
	return er.Code
}

func assertUntouched(t *testing.T, path, want string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("existing target is gone: %v", err)
	}
	if string(b) != want {
		t.Errorf("existing target was overwritten: %q", b)
	}
	if lo := leftoverTemps(t, filepath.Dir(path)); len(lo) != 0 {
		t.Errorf("temp files left beside the target: %v", lo)
	}
}

func TestUploadStreamWritesVerifiedFile(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	target := filepath.Join(t.TempDir(), "sub", "f.bin")
	body := patternBytes(300 << 10)

	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, streamUploadReq(f, streamToken(f), target, digestHex(body), io.NopCloser(bytes.NewReader(body))))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("stored %d bytes that differ from the %d sent", len(got), len(body))
	}
	var resp struct {
		Bytes  int64  `json:"bytes"`
		Sha256 string `json:"sha256"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Bytes != int64(len(body)) || resp.Sha256 != digestHex(body) {
		t.Errorf("reply = %+v, want bytes=%d sha256=%s", resp, len(body), digestHex(body))
	}
	if lo := leftoverTemps(t, filepath.Dir(target)); len(lo) != 0 {
		t.Errorf("temp files left behind: %v", lo)
	}
}

// Authentication must not depend on the body. A request that fails it is turned
// away before one body byte is read, so an unauthenticated caller cannot make
// the server receive anything, let alone store it.
func TestUploadStreamAuthenticatesBeforeReadingBody(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	tok := streamToken(f)
	target := filepath.Join(t.TempDir(), "f.bin")
	mustWrite(t, target, "ORIGINAL")
	body := []byte("unauthenticated payload")

	for _, c := range []struct {
		name   string
		mutate func(*http.Request)
	}{
		{"bad signature", func(r *http.Request) { r.Header.Set(proto.HdrSig, strings.Repeat("00", 64)) }},
		{"digest swapped after signing", func(r *http.Request) { r.Header.Set(proto.HdrBodySha256, digestHex([]byte("x"))) }},
		{"no digest", func(r *http.Request) { r.Header.Del(proto.HdrBodySha256) }},
		{"unknown token", func(r *http.Request) { r.Header.Set(proto.HdrToken, "deadbeef") }},
	} {
		cb := &countingBody{r: bytes.NewReader(body)}
		r := streamUploadReq(f, tok, target, digestHex(body), cb)
		c.mutate(r)
		rec := httptest.NewRecorder()
		f.srv.Handler().ServeHTTP(rec, r)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", c.name, rec.Code)
		}
		if cb.read != 0 {
			t.Errorf("%s: read %d body bytes before authenticating", c.name, cb.read)
		}
		assertUntouched(t, target, "ORIGINAL")
	}
}

// A body that does not hash to the signed digest (tampered in flight, or a file
// that changed between the client's hashing pass and its sending pass) must
// never replace the target.
func TestUploadStreamRejectsBodyNotMatchingDigest(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	target := filepath.Join(t.TempDir(), "f.bin")
	mustWrite(t, target, "ORIGINAL")
	announced := digestHex([]byte("what the client hashed"))

	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, streamUploadReq(f, streamToken(f), target, announced, io.NopCloser(strings.NewReader("what actually arrived"))))
	if rec.Code != http.StatusBadRequest || errorCode(t, rec) != proto.CodeIntegrity {
		t.Errorf("status %d %s, want 400 %s", rec.Code, rec.Body.String(), proto.CodeIntegrity)
	}
	assertUntouched(t, target, "ORIGINAL")
}

// The body cap still applies; streaming changes where the bytes go, not how many
// the server accepts.
func TestUploadStreamEnforcesBodyCap(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	f.srv.cfg.MaxBodyBytes = 64 << 10
	target := filepath.Join(t.TempDir(), "f.bin")
	mustWrite(t, target, "ORIGINAL")
	body := patternBytes(200 << 10)

	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, streamUploadReq(f, streamToken(f), target, digestHex(body), io.NopCloser(bytes.NewReader(body))))
	if rec.Code != http.StatusRequestEntityTooLarge || errorCode(t, rec) != proto.CodeTooLarge {
		t.Errorf("status %d %s, want 413 %s", rec.Code, rec.Body.String(), proto.CodeTooLarge)
	}
	assertUntouched(t, target, "ORIGINAL")

	// A chunked body declares no length, so only the reader's cap can stop it.
	r := streamUploadReq(f, streamToken(f), target, digestHex(body), io.NopCloser(bytes.NewReader(body)))
	r.ContentLength = -1
	rec = httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, r)
	if rec.Code != http.StatusRequestEntityTooLarge || errorCode(t, rec) != proto.CodeTooLarge {
		t.Errorf("undeclared length: status %d %s, want 413 %s", rec.Code, rec.Body.String(), proto.CodeTooLarge)
	}
	assertUntouched(t, target, "ORIGINAL")
}

// A client that disconnects halfway leaves a partial temp file; it must be
// removed, and the target must be the file it was before.
func TestUploadStreamCutShortLeavesTargetAlone(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	target := filepath.Join(t.TempDir(), "f.bin")
	mustWrite(t, target, "ORIGINAL")
	body := patternBytes(200 << 10)
	cb := &countingBody{r: bytes.NewReader(body[:len(body)/2]), err: io.ErrUnexpectedEOF}

	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, streamUploadReq(f, streamToken(f), target, digestHex(body), cb))
	if rec.Code == http.StatusOK {
		t.Fatal("an upload cut short was reported as success")
	}
	assertUntouched(t, target, "ORIGINAL")
}
