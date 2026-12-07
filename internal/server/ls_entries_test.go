package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"remote/internal/client"
	"remote/internal/proto"
)

// fakeDirEntry stands in for an entry whose details cannot be read. On Windows
// the listing already carries them, but elsewhere Info is an lstat that fails
// when the entry vanishes between the listing and the call.
type fakeDirEntry struct {
	name    string
	dir     bool
	size    int64
	infoErr error
}

func (e fakeDirEntry) Name() string      { return e.name }
func (e fakeDirEntry) IsDir() bool       { return e.dir }
func (e fakeDirEntry) Type() fs.FileMode { return 0 }
func (e fakeDirEntry) Info() (fs.FileInfo, error) {
	if e.infoErr != nil {
		return nil, e.infoErr
	}
	return fakeFileInfo{e}, nil
}

type fakeFileInfo struct{ e fakeDirEntry }

func (i fakeFileInfo) Name() string       { return i.e.name }
func (i fakeFileInfo) Size() int64        { return i.e.size }
func (i fakeFileInfo) Mode() fs.FileMode  { return 0o644 }
func (i fakeFileInfo) ModTime() time.Time { return time.Date(2026, 9, 14, 20, 0, 0, 0, time.UTC) }
func (i fakeFileInfo) IsDir() bool        { return i.e.dir }
func (i fakeFileInfo) Sys() any           { return nil }

// An entry that cannot be stat'ed stays in the listing, marked, instead of
// disappearing: a listing that silently lacks entries reads as complete.
func TestLsEntriesKeepsEntriesItCannotStat(t *testing.T) {
	gone := errors.New("lstat b.log: no such file or directory")
	resp := lsEntries([]fs.DirEntry{
		fakeDirEntry{name: "a.log", size: 3},
		fakeDirEntry{name: "b.log", infoErr: gone},
		fakeDirEntry{name: "c", dir: true},
	}, "", 0)
	if len(resp.Entries) != 3 {
		t.Fatalf("got %d entries, want 3: %+v", len(resp.Entries), resp.Entries)
	}
	if e := resp.Entries[1]; e.Name != "b.log" || e.Error != gone.Error() || e.ModTime != "" {
		t.Errorf("unreadable entry = %+v", e)
	}
	if e := resp.Entries[0]; e.Error != "" || e.Size != 3 || e.ModTime == "" {
		t.Errorf("readable entry = %+v", e)
	}
	if resp.Matched != 3 || resp.Truncated {
		t.Errorf("matched=%d truncated=%v, want 3 false", resp.Matched, resp.Truncated)
	}
}

// --glob filters by name and --max cuts the listing, keeping the listing's own
// order and still counting every match so the caller knows how much was left out.
func TestLsEntriesGlobAndMax(t *testing.T) {
	var entries []fs.DirEntry
	for i := 0; i < 50; i++ {
		ext := ".txt"
		if i%5 == 0 {
			ext = ".log"
		}
		entries = append(entries, fakeDirEntry{name: fmt.Sprintf("f%02d%s", i, ext)})
	}
	names := func(r proto.LsResponse) []string {
		var out []string
		for _, e := range r.Entries {
			out = append(out, e.Name)
		}
		return out
	}

	all := lsEntries(entries, "", 0)
	if len(all.Entries) != 50 || all.Matched != 50 || all.Truncated {
		t.Fatalf("no options: %d entries, matched=%d truncated=%v", len(all.Entries), all.Matched, all.Truncated)
	}
	logs := lsEntries(entries, "*.log", 0)
	if want := []string{"f00.log", "f05.log", "f10.log", "f15.log", "f20.log", "f25.log", "f30.log", "f35.log", "f40.log", "f45.log"}; !reflect.DeepEqual(names(logs), want) {
		t.Errorf("glob: %v", names(logs))
	}
	capped := lsEntries(entries, "*.log", 3)
	if !reflect.DeepEqual(names(capped), []string{"f00.log", "f05.log", "f10.log"}) || capped.Matched != 10 || !capped.Truncated {
		t.Errorf("glob+max: %v matched=%d truncated=%v", names(capped), capped.Matched, capped.Truncated)
	}
	exact := lsEntries(entries, "*.log", 10)
	if len(exact.Entries) != 10 || exact.Truncated {
		t.Errorf("max equal to the matches must not report truncation: %d %v", len(exact.Entries), exact.Truncated)
	}
}

func getLs(t *testing.T, s *Server, query url.Values) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	s.fsLs(rec, httptest.NewRequest(http.MethodGet, "/fs/ls?"+query.Encode(), nil), nil)
	return rec
}

func TestFsLsOptionsThroughHandler(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	dir := t.TempDir()
	for _, n := range []string{"b.log", "a.txt", "c.log"} {
		mustWrite(t, filepath.Join(dir, n), n)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Default: unchanged shape and order, no truncation fields.
	rec := getLs(t, f.srv, url.Values{"path": {dir}})
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "truncated") {
		t.Fatalf("default ls: %d %s", rec.Code, rec.Body.String())
	}
	var def proto.LsResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &def)
	if len(def.Entries) != 4 || def.Entries[0].Name != "a.txt" || def.Entries[3].Name != "sub" {
		t.Errorf("default ls entries: %+v", def.Entries)
	}

	rec = getLs(t, f.srv, url.Values{"path": {dir}, "glob": {"*.log"}, "max": {"1"}})
	var got proto.LsResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if rec.Code != http.StatusOK || len(got.Entries) != 1 || got.Entries[0].Name != "b.log" || got.Matched != 2 || !got.Truncated {
		t.Errorf("glob+max: %d %+v", rec.Code, got)
	}

	for _, bad := range []url.Values{
		{"path": {dir}, "glob": {"["}},
		{"path": {dir}, "max": {"-1"}},
		{"path": {dir}, "max": {"lots"}},
	} {
		if rec := getLs(t, f.srv, bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%v: status %d, want 400", bad, rec.Code)
		}
	}
}

// A capped listing of a big directory stays small: the response carries the
// requested entries and a count, not every name in the directory.
func TestLsEntriesResponseSizeIsBoundedByMax(t *testing.T) {
	entries := make([]fs.DirEntry, 100000)
	for i := range entries {
		entries[i] = fakeDirEntry{name: fmt.Sprintf("device-%06d.log", i), size: 1234}
	}
	body, err := json.Marshal(lsEntries(entries, "", 100))
	if err != nil {
		t.Fatal(err)
	}
	if len(body) > 16<<10 {
		t.Errorf("a 100-entry listing of a 100000-entry directory is %d bytes", len(body))
	}
}

// A remoted from before --glob and --max ignores both and sends the whole
// listing; the client applies them itself, so the caller gets the same answer.
func TestClientLsAppliesOptionsAgainstOldServer(t *testing.T) {
	f := newDownloadFixture(t)
	mux := f.srv.Handler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fs/ls" {
			writeJSON(w, http.StatusOK, proto.LsResponse{Path: "x", Entries: []proto.LsEntry{
				{Name: "a.txt"}, {Name: "b.log"}, {Name: "c.log"}, {Name: "d.log"},
			}})
			return
		}
		mux.ServeHTTP(w, r)
	}))
	defer ts.Close()
	c, s := loginForDownload(t, f, ts)

	got, err := c.Ls(s, "x", client.LsOptions{Glob: "*.log", Max: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Entries) != 2 || got.Entries[0].Name != "b.log" || got.Entries[1].Name != "c.log" || got.Matched != 3 || !got.Truncated {
		t.Errorf("options against an old server: %+v", got)
	}
	all, err := c.Ls(s, "x", client.LsOptions{})
	if err != nil || len(all.Entries) != 4 || all.Truncated {
		t.Errorf("no options: %+v %v", all, err)
	}
}
