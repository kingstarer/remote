package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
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

	"remote/internal/client"
	"remote/internal/proto"
)

// refServeDownload is the previous body: hash the whole file, rewind, then send
// it. It stays here as the control for the benchmark, because the streamed
// version has to be compared against what it replaced.
func refServeDownload(w http.ResponseWriter, path string) {
	f, err := os.Open(path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		http.Error(w, "not a file", http.StatusBadRequest)
		return
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_, _ = f.Seek(0, io.SeekStart)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Rmt-Sha256", hex.EncodeToString(h.Sum(nil)))
	w.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}

func serveDownloadTestServer(t testing.TB, streamed bool) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Query().Get("path")
		if streamed {
			serveDownload(w, path)
			return
		}
		refServeDownload(w, path)
	}))
	t.Cleanup(ts.Close)
	return ts
}

// The digest is only known once the last byte has been written, so it travels in
// a trailer. Content-Length has to be dropped for that, since trailers ride on
// chunked encoding — and the digest must not appear as a plain header, because
// producing it up front is exactly the extra file pass this removes.
func TestServeDownloadSendsDigestAsTrailer(t *testing.T) {
	body := patternBytes(200 << 10)
	path := filepath.Join(t.TempDir(), "payload.bin")
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	ts := serveDownloadTestServer(t, true)
	resp, err := http.Get(ts.URL + "?path=" + url.QueryEscape(path))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("body mismatch: got %d bytes, want %d", len(got), len(body))
	}
	want := sha256.Sum256(body)
	if digest := resp.Trailer.Get("X-Rmt-Sha256"); digest != hex.EncodeToString(want[:]) {
		t.Errorf("trailer digest = %q, want %q", digest, hex.EncodeToString(want[:]))
	}
	if resp.Header.Get("X-Rmt-Sha256") != "" {
		t.Error("digest is still sent as a regular header")
	}
	if resp.ContentLength != -1 {
		t.Errorf("Content-Length = %d, want chunked (trailers need it)", resp.ContentLength)
	}
}

func TestServeDownloadRejectsUnusablePath(t *testing.T) {
	for _, c := range []struct{ name, path string }{
		{"missing file", filepath.Join(t.TempDir(), "absent.bin")},
		{"directory", t.TempDir()},
	} {
		rec := httptest.NewRecorder()
		if _, ok := serveDownload(rec, c.path); ok {
			t.Errorf("%s: reported success", c.name)
		}
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", c.name, rec.Code)
		}
	}
}

// newDownloadFixture is the same fixture the end-to-end certificate test builds:
// login checks the source address against the certificate and its ARP entry, so
// both have to match loopback for a login to succeed.
func newDownloadFixture(t *testing.T) *pubkeyFixture {
	t.Helper()
	f := newPubkeyFixture(t, func(c *Client) {
		c.IP = "127.0.0.1"
		c.MAC = "00-00-5E-00-53-2A"
	})
	f.srv.arp = newARPCache(time.Minute, func() (map[string]string, error) {
		return map[string]string{"127.0.0.1": "00-00-5E-00-53-2A"}, nil
	})
	return f
}

// downloadServer exposes the fixture's real routes (so login works) but routes
// /fs/download through the implementation under test.
func downloadServer(t testing.TB, f *pubkeyFixture, streamed bool) *httptest.Server {
	t.Helper()
	mux := f.srv.Handler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fs/download" {
			path := r.URL.Query().Get("path")
			if streamed {
				serveDownload(w, path)
				return
			}
			refServeDownload(w, path)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

// loginForDownload returns a client that has completed certificate login against
// ts, which is the state a real caller is in before pulling a file.
func loginForDownload(t *testing.T, f *pubkeyFixture, ts *httptest.Server) (*client.Client, client.Session) {
	t.Helper()
	keyPath := filepath.Join(t.TempDir(), "id.key")
	if err := os.WriteFile(keyPath, []byte(proto.EncodePrivKey(f.cliPriv)), 0o600); err != nil {
		t.Fatal(err)
	}
	c := client.New(strings.TrimPrefix(ts.URL, "http://"))
	s, err := c.LoginPubkey(keyPath, "")
	if err != nil {
		t.Fatalf("LoginPubkey: %v", err)
	}
	return c, s
}

// The happy path, with both halves wired together.
func TestClientDownloadVerifiesTrailerDigest(t *testing.T) {
	f := newDownloadFixture(t)
	ts := downloadServer(t, f, true)
	c, s := loginForDownload(t, f, ts)

	body := patternBytes(120 << 10)
	remote := filepath.Join(t.TempDir(), "payload.bin")
	if err := os.WriteFile(remote, body, 0o644); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(t.TempDir(), "out.bin")
	n, err := c.Download(s, remote, local)
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if n != len(body) {
		t.Errorf("downloaded %d bytes, want %d", n, len(body))
	}
	got, err := os.ReadFile(local)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, body) {
		t.Error("downloaded file differs from the remote file")
	}
}

// The mismatch below must fail the download. If the client stops reading the
// trailer it sees no digest at all, skips verification, and saves a payload that
// does not match what it was told — the failure this test exists to catch.
func TestClientRejectsWrongTrailerDigest(t *testing.T) {
	f := newDownloadFixture(t)
	mux := f.srv.Handler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fs/download" {
			w.Header().Set("Trailer", "X-Rmt-Sha256")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("payload the digest below does not cover"))
			w.Header().Set("X-Rmt-Sha256", strings.Repeat("ab", 32))
			return
		}
		mux.ServeHTTP(w, r)
	}))
	defer ts.Close()

	c, s := loginForDownload(t, f, ts)
	local := filepath.Join(t.TempDir(), "out.bin")
	if _, err := c.Download(s, "ignored/path", local); err == nil {
		t.Fatal("download with a wrong trailer digest succeeded: the client is not verifying it")
	}
	if _, err := os.Stat(local); err == nil {
		t.Error("a rejected download must not leave a file behind")
	}
}

// The client must also still work when the digest arrives as a plain header, so
// a new client against an older server does not silently lose verification.
func TestClientAcceptsHeaderDigest(t *testing.T) {
	f := newDownloadFixture(t)
	mux := f.srv.Handler()
	body := []byte("header-era payload")
	sum := sha256.Sum256(body)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fs/download" {
			w.Header().Set("X-Rmt-Sha256", hex.EncodeToString(sum[:]))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	defer ts.Close()

	c, s := loginForDownload(t, f, ts)
	local := filepath.Join(t.TempDir(), "out.bin")
	n, err := c.Download(s, "ignored/path", local)
	if err != nil {
		t.Fatalf("Download against a header-only server: %v", err)
	}
	if n != len(body) {
		t.Errorf("downloaded %d bytes, want %d", n, len(body))
	}
}

func benchDownload(b *testing.B, streamed bool) {
	body := patternBytes(64 << 20)
	path := filepath.Join(b.TempDir(), "big.bin")
	if err := os.WriteFile(path, body, 0o644); err != nil {
		b.Fatal(err)
	}
	ts := serveDownloadTestServer(b, streamed)
	hc := &http.Client{}
	target := ts.URL + "?path=" + url.QueryEscape(path)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resp, err := hc.Get(target)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			b.Fatal(err)
		}
		resp.Body.Close()
	}
}

func BenchmarkDownloadWholeFileHash(b *testing.B) { benchDownload(b, false) }
func BenchmarkDownloadStreamed(b *testing.B)      { benchDownload(b, true) }
