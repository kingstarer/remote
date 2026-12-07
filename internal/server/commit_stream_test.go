package server

import (
	"bytes"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"remote/internal/proto"
)

type commitFixture struct {
	f      *pubkeyFixture
	tok    string
	target string
	grant  proto.Grant
}

// newCommitFixture locks target (holding "ORIGINAL") for the fixture's session,
// the state a checkout leaves behind before its checkin.
func newCommitFixture(t *testing.T, hard bool) *commitFixture {
	t.Helper()
	f := newPubkeyFixture(t, nil)
	f.srv.locks = newLockRegistry()
	target := filepath.Join(t.TempDir(), "checked-out.txt")
	mustWrite(t, target, "ORIGINAL")
	tok := streamToken(f)
	grants, conflict := f.srv.locks.tryAcquire(holder{owner: tok}, []string{target}, time.Hour, hard, "", time.Now())
	if conflict != nil || len(grants) != 1 {
		t.Fatalf("acquire: %+v %+v", grants, conflict)
	}
	t.Cleanup(func() { f.srv.locks.release(tok, []string{target}, []string{grants[0].Token}) })
	return &commitFixture{f: f, tok: tok, target: target, grant: grants[0]}
}

// req builds a signed /fs/commit-stream request declaring content's crc and size
// and announcing announced as the body digest; body is what actually gets sent.
func (c *commitFixture) req(content []byte, announced string, body io.ReadCloser, unlock bool) *http.Request {
	q := url.Values{}
	q.Set("path", c.target)
	q.Set("token", c.grant.Token)
	q.Set("baseCrc", strconv.FormatUint(uint64(c.grant.Crc32), 10))
	q.Set("baseSize", strconv.FormatInt(c.grant.Size, 10))
	q.Set("newCrc", strconv.FormatUint(uint64(crc32.ChecksumIEEE(content)), 10))
	q.Set("newSize", strconv.Itoa(len(content)))
	if unlock {
		q.Set("unlock", "1")
	}
	path := "/fs/commit-stream?" + q.Encode()
	r := httptest.NewRequest(http.MethodPost, path, body)
	r.RemoteAddr = fixtureIP + ":50000"
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce := randHex(16)
	r.Header.Set(proto.HdrToken, c.tok)
	r.Header.Set(proto.HdrTs, ts)
	r.Header.Set(proto.HdrNonce, nonce)
	r.Header.Set(proto.HdrBodySha256, announced)
	r.Header.Set(proto.HdrSig, proto.SignIDSum(c.f.cliPriv, http.MethodPost, path, ts, nonce, announced))
	return r
}

func (c *commitFixture) serve(r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	c.f.srv.Handler().ServeHTTP(rec, r)
	return rec
}

func TestCommitStreamWritesAndUnlocks(t *testing.T) {
	c := newCommitFixture(t, false)
	content := []byte("NEW CONTENT\r\n")
	rec := c.serve(c.req(content, digestHex(content), io.NopCloser(bytes.NewReader(content)), true))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if b, _ := os.ReadFile(c.target); !bytes.Equal(b, content) {
		t.Errorf("target = %q", b)
	}
	if held := c.f.srv.locks.list(c.tok, time.Now()); len(held) != 0 {
		t.Errorf("unlock=1 left the lock held: %+v", held)
	}
	if lo := leftoverTemps(t, filepath.Dir(c.target)); len(lo) != 0 {
		t.Errorf("temp files left behind: %v", lo)
	}
}

// Fencing and baseline need no body, so a checkin that would be refused anyway
// is refused before the file is transferred.
func TestCommitStreamRefusesBeforeReadingBody(t *testing.T) {
	content := []byte("NEW")
	for _, tc := range []struct {
		name string
		prep func(c *commitFixture)
		code string
	}{
		{"not the lock owner", func(c *commitFixture) { c.grant.Token = "forged" }, proto.CodeNotOwner},
		{"file changed since checkout", func(c *commitFixture) { mustWrite(t, c.target, "SOMEONE ELSE") }, proto.CodeBaselineDiff},
	} {
		c := newCommitFixture(t, false)
		tc.prep(c)
		before, _ := os.ReadFile(c.target)
		cb := &countingBody{r: bytes.NewReader(content)}
		rec := c.serve(c.req(content, digestHex(content), cb, true))
		if rec.Code != http.StatusConflict || errorCode(t, rec) != tc.code {
			t.Errorf("%s: %d %s, want 409 %s", tc.name, rec.Code, rec.Body.String(), tc.code)
		}
		if cb.read != 0 {
			t.Errorf("%s: read %d body bytes before refusing", tc.name, cb.read)
		}
		assertUntouched(t, c.target, string(before))
	}
}

// The bytes must match both the signed digest and the declared crc/size.
func TestCommitStreamIntegrity(t *testing.T) {
	content := []byte("DECLARED")
	for _, tc := range []struct {
		name      string
		announced string
		body      []byte
	}{
		{"body differs from the signed digest", digestHex(content), []byte("ARRIVED!")},
		{"digest matches the body but not the declared crc/size", digestHex([]byte("OTHER")), []byte("OTHER")},
	} {
		c := newCommitFixture(t, false)
		rec := c.serve(c.req(content, tc.announced, io.NopCloser(bytes.NewReader(tc.body)), false))
		if rec.Code != http.StatusBadRequest || errorCode(t, rec) != proto.CodeIntegrity {
			t.Errorf("%s: %d %s, want 400 %s", tc.name, rec.Code, rec.Body.String(), proto.CodeIntegrity)
		}
		assertUntouched(t, c.target, "ORIGINAL")
	}
}

// changingBody edits the target once the upload is under way, the race a soft
// lock does not prevent.
type changingBody struct {
	r       io.Reader
	target  string
	changed bool
}

func (b *changingBody) Read(p []byte) (int, error) {
	if !b.changed {
		b.changed = true
		if err := os.WriteFile(b.target, []byte("EDITED DURING UPLOAD"), 0o644); err != nil {
			return 0, err
		}
	}
	return b.r.Read(p)
}

func (b *changingBody) Close() error { return nil }

// The baseline is checked again right before the rename: a file changed while
// the new content was still arriving must not be overwritten.
func TestCommitStreamBaselineChangedDuringUpload(t *testing.T) {
	c := newCommitFixture(t, false)
	content := []byte("NEW")
	rec := c.serve(c.req(content, digestHex(content), &changingBody{r: bytes.NewReader(content), target: c.target}, true))
	if rec.Code != http.StatusConflict || errorCode(t, rec) != proto.CodeBaselineDiff {
		t.Fatalf("%d %s, want 409 %s", rec.Code, rec.Body.String(), proto.CodeBaselineDiff)
	}
	assertUntouched(t, c.target, "EDITED DURING UPLOAD")
}

// Under a hard lock the daemon's own hold is dropped only for the rename, and
// taken again when the lock is kept.
func TestCommitStreamUnderHardLock(t *testing.T) {
	c := newCommitFixture(t, true)
	content := []byte("NEW UNDER HARD LOCK")
	rec := c.serve(c.req(content, digestHex(content), io.NopCloser(bytes.NewReader(content)), false))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if b, _ := os.ReadFile(c.target); !bytes.Equal(b, content) {
		t.Errorf("target = %q", b)
	}
	if err := os.WriteFile(c.target, []byte("outside write"), 0o644); err == nil {
		t.Error("the hard hold was not re-established after the commit")
	}
}

// Checkin through the real client: memory stays at a buffer, and a remoted
// without the streaming endpoint still takes the checkin through /fs/commit.
func TestClientCommitStreamsAndFallsBack(t *testing.T) {
	for _, old := range []bool{false, true} {
		f := newDownloadFixture(t)
		f.srv.locks = newLockRegistry()
		f.srv.cfg.MaxBodyBytes = 256 << 20
		mux := f.srv.Handler()
		var streamHits int32
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/fs/commit-stream" {
				atomic.AddInt32(&streamHits, 1)
				if old {
					http.NotFound(w, r)
					return
				}
			}
			mux.ServeHTTP(w, r)
		}))
		c, s := loginForDownload(t, f, ts)

		dir := t.TempDir()
		remote := filepath.Join(dir, "remote.bin")
		mustWrite(t, remote, "ORIGINAL")
		grants, conflict := f.srv.locks.tryAcquire(holder{owner: s.TokenId}, []string{remote}, time.Hour, false, "", time.Now())
		if conflict != nil {
			t.Fatalf("acquire: %+v", conflict)
		}
		size := 64 << 20
		if old {
			size = 1 << 20
		}
		local := filepath.Join(dir, "local.bin")
		if err := os.WriteFile(local, patternBytes(size), 0o644); err != nil {
			t.Fatal(err)
		}

		var resp proto.CommitResponse
		var err error
		allocated := allocatedDuring(func() {
			resp, err = c.Commit(s, local, remote, grants[0].Token, grants[0].Crc32, grants[0].Size, true)
		})
		ts.Close()
		if err != nil {
			t.Fatalf("old=%v: Commit: %v", old, err)
		}
		if fileDigest(t, remote) != fileDigest(t, local) || resp.Size != int64(size) {
			t.Fatalf("old=%v: remote differs from local after checkin (%+v)", old, resp)
		}
		if atomic.LoadInt32(&streamHits) != 1 {
			t.Errorf("old=%v: stream endpoint tried %d times, want 1", old, streamHits)
		}
		if !old && allocated > 16<<20 {
			t.Errorf("checking in %d MiB allocated %d MiB: the file is being buffered", size>>20, allocated>>20)
		}
	}
}
