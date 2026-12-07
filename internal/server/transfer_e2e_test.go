package server

import (
	"bufio"
	"crypto/sha256"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
)

func fileDigest(t *testing.T, path string) [sha256.Size]byte {
	t.Helper()
	fh, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	h := sha256.New()
	if _, err := io.Copy(h, fh); err != nil {
		t.Fatal(err)
	}
	var out [sha256.Size]byte
	copy(out[:], h.Sum(nil))
	return out
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// allocatedDuring reports the bytes allocated process-wide while fn runs, which
// covers the in-process server as well as the client.
func allocatedDuring(fn func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// A transfer must cost a fixed buffer, not a copy of the file. Buffered, an
// upload held the file on both ends at once (client ReadFile, server ReadAll)
// and a download held it on the client, so the 512 MiB body cap was also
// roughly what a single transfer could pin in memory.
func TestTransfersDoNotBufferTheFile(t *testing.T) {
	f := newDownloadFixture(t)
	f.srv.cfg.MaxBodyBytes = 256 << 20
	ts := httptest.NewServer(f.srv.Handler())
	defer ts.Close()
	c, s := loginForDownload(t, f, ts)

	const size = 64 << 20
	dir := t.TempDir()
	local := filepath.Join(dir, "src.bin")
	remote := filepath.Join(dir, "remote", "dst.bin")
	back := filepath.Join(dir, "back.bin")
	func() {
		out, err := os.Create(local)
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		bw := bufio.NewWriter(out)
		for i := 0; i < size; i++ {
			_ = bw.WriteByte(byte(i % 251))
		}
		if err := bw.Flush(); err != nil {
			t.Fatal(err)
		}
	}()

	upload := allocatedDuring(func() {
		if err := c.Upload(s, local, remote); err != nil {
			t.Fatalf("Upload: %v", err)
		}
	})
	download := allocatedDuring(func() {
		if _, err := c.Download(s, remote, back); err != nil {
			t.Fatalf("Download: %v", err)
		}
	})
	want := fileDigest(t, local)
	if fileDigest(t, remote) != want {
		t.Fatal("uploaded file differs from the source")
	}
	if fileDigest(t, back) != want {
		t.Fatal("downloaded file differs from the source")
	}

	t.Logf("%d MiB file: upload allocated %d KiB, download %d KiB", size>>20, upload>>10, download>>10)
	const budget = 16 << 20
	if upload > budget {
		t.Errorf("uploading %d MiB allocated %d MiB: the file is being buffered", size>>20, upload>>20)
	}
	if download > budget {
		t.Errorf("downloading %d MiB allocated %d MiB: the file is being buffered", size>>20, download>>20)
	}
}

// A remoted from before the streaming endpoint answers 404 for it (the mux has
// no such route). The client must try the new endpoint first and then fall back
// to /fs/upload, so a new client keeps working against an old server.
func TestUploadFallsBackWhenServerLacksStreamEndpoint(t *testing.T) {
	f := newDownloadFixture(t)
	mux := f.srv.Handler()
	var streamHits int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fs/upload-stream" {
			atomic.AddInt32(&streamHits, 1)
			http.NotFound(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	defer ts.Close()
	c, s := loginForDownload(t, f, ts)

	dir := t.TempDir()
	local := filepath.Join(dir, "src.txt")
	remote := filepath.Join(dir, "remote", "dst.txt")
	mustWrite(t, local, "uploaded through the old endpoint")
	if err := c.Upload(s, local, remote); err != nil {
		t.Fatalf("Upload against a server without the stream endpoint: %v", err)
	}
	if b, _ := os.ReadFile(remote); string(b) != "uploaded through the old endpoint" {
		t.Errorf("remote content = %q", b)
	}
	if n := atomic.LoadInt32(&streamHits); n != 1 {
		t.Errorf("stream endpoint tried %d times, want 1", n)
	}
}

// A download whose connection dies partway must fail and leave an existing
// local file exactly as it was, with no partial file beside it.
func TestDownloadCutShortKeepsExistingFile(t *testing.T) {
	f := newDownloadFixture(t)
	mux := f.srv.Handler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/fs/download" {
			mux.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Trailer", "X-Rmt-Sha256")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(patternBytes(300 << 10))
		w.(http.Flusher).Flush()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	defer ts.Close()
	c, s := loginForDownload(t, f, ts)

	dir := t.TempDir()
	local := filepath.Join(dir, "keep.bin")
	mustWrite(t, local, "ORIGINAL")
	if _, err := c.Download(s, "ignored/path", local); err == nil {
		t.Fatal("a download cut short was reported as success")
	}
	if b, _ := os.ReadFile(local); string(b) != "ORIGINAL" {
		t.Errorf("existing local file was overwritten: %q", b)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, ".remote-dl-*")); len(m) != 0 {
		t.Errorf("partial download left behind: %v", m)
	}
}
