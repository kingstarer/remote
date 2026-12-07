package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"remote/internal/proto"
)

// `remote edit` must be a byte-level replacement: only the matched span may
// change. Two properties matter in this project and are easy to lose silently:
//
//   - mixed line endings are common (different tools wrote different lines), so
//     the edit must NOT normalize CRLF/LF — that would show up as a whole-file
//     diff and bury the one real change;
//   - files are not always UTF-8 (GBK logs are normal here), so the edit must
//     NOT decode/recode the content.
//
// These tests compare the file byte for byte after the edit, because "it looks
// right in a text editor" is exactly the failure mode being guarded against.

func newEditServer(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	al, err := newAuditLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = al.Close() })
	return &Server{
		cfg:       Config{MaxBodyBytes: 1 << 20, JobDir: filepath.Join(dir, "jobs"), LogDir: dir},
		auth:      newAuthRegistry(time.Hour, time.Hour),
		hostname:  "test-host",
		startedAt: time.Now(),
		audit:     al,
	}
}

// editOnce drives the handler directly (the byte behaviour is what is under
// test here, not the token guard) and returns the replacement count or the
// error code.
func editOnce(t *testing.T, s *Server, path, old, new string, all bool) (int, string) {
	t.Helper()
	return editOnceReq(t, s, proto.EditRequest{Path: path, Old: old, New: new, All: all})
}

// editOnceReq is editOnce with the whole request, so tests can drive the GBK
// path too.
func editOnceReq(t *testing.T, s *Server, er proto.EditRequest) (int, string) {
	t.Helper()
	body, err := json.Marshal(er)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req, err := http.NewRequest(http.MethodPost, "/fs/edit", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	s.fsEdit(rec, req, body)
	if rec.Code != http.StatusOK {
		var e proto.ErrorResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &e)
		return 0, e.Code
	}
	var resp proto.EditResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	return resp.Replaced, ""
}

// mixedFile is a small file that exercises everything that could be "helpfully"
// rewritten: CRLF and bare LF in one file, a GBK line, and a UTF-8 Chinese line.
func mixedFile() []byte {
	gbk := []byte{0xCA, 0xA7, 0xB0, 0xDC} // "失败" encoded in GBK, invalid as UTF-8
	out := []byte("alpha\r\nbeta\ngamma\r\n")
	out = append(out, gbk...)
	out = append(out, []byte("\ndelta\r\n")...)
	out = append(out, []byte("中文行\r\n")...) // valid UTF-8
	return append(out, []byte("omega\n")...)
}

func TestEditChangesOnlyTheMatchedSpan(t *testing.T) {
	s := newEditServer(t)
	p := filepath.Join(t.TempDir(), "mixed.txt")
	orig := mixedFile()
	if err := os.WriteFile(p, orig, 0o644); err != nil {
		t.Fatal(err)
	}

	n, code := editOnce(t, s, p, "beta", "BETA", false)
	if n != 1 || code != "" {
		t.Fatalf("replaced=%d code=%q, want 1 and no error", n, code)
	}

	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.Replace(orig, []byte("beta"), []byte("BETA"), 1)
	if !bytes.Equal(got, want) {
		t.Fatalf("edit touched bytes outside the match:\n got %q\nwant %q", got, want)
	}
	// Spell out the two things that must survive, so a regression names itself.
	if bytes.Count(got, []byte("\r\n")) != bytes.Count(orig, []byte("\r\n")) {
		t.Errorf("CRLF count changed: %d -> %d", bytes.Count(orig, []byte("\r\n")), bytes.Count(got, []byte("\r\n")))
	}
	if bytes.Count(got, []byte{'\n'}) != bytes.Count(orig, []byte{'\n'}) {
		t.Errorf("LF count changed: %d -> %d", bytes.Count(orig, []byte{'\n'}), bytes.Count(got, []byte{'\n'}))
	}
	if !bytes.Contains(got, []byte{0xCA, 0xA7, 0xB0, 0xDC}) {
		t.Error("the GBK line was recoded or lost")
	}
}

// The same guarantee must hold for the "replace every occurrence" mode: all
// matches change, nothing else does.
func TestEditAllChangesOnlyTheMatches(t *testing.T) {
	s := newEditServer(t)
	p := filepath.Join(t.TempDir(), "mixed.txt")
	orig := mixedFile()
	if err := os.WriteFile(p, orig, 0o644); err != nil {
		t.Fatal(err)
	}

	n, code := editOnce(t, s, p, "a", "A", true)
	if code != "" {
		t.Fatalf("all=true rejected: %q", code)
	}
	wantN := bytes.Count(orig, []byte("a"))
	if n != wantN {
		t.Fatalf("replaced=%d, want %d", n, wantN)
	}
	got, _ := os.ReadFile(p)
	if want := bytes.ReplaceAll(orig, []byte("a"), []byte("A")); !bytes.Equal(got, want) {
		t.Fatalf("all=true changed bytes outside the matches:\n got %q\nwant %q", got, want)
	}
}

// A non-UTF-8 file is NOT decoded: a UTF-8 needle for text that exists only in
// GBK must not match. Failing to match is the safe direction — a "helpful"
// decode would rewrite the whole file into UTF-8.
func TestEditDoesNotRecodeNonUTF8(t *testing.T) {
	s := newEditServer(t)
	p := filepath.Join(t.TempDir(), "gbk.log")
	orig := mixedFile()
	if err := os.WriteFile(p, orig, 0o644); err != nil {
		t.Fatal(err)
	}

	if n, code := editOnce(t, s, p, "失败", "成功", false); n != 0 || code == "" {
		t.Fatalf("a UTF-8 needle matched a GBK-only file (replaced=%d code=%q)", n, code)
	}
	got, _ := os.ReadFile(p)
	if !bytes.Equal(got, orig) {
		t.Fatalf("a failed edit still modified the file:\n got %q\n orig %q", got, orig)
	}

	// The ASCII replacement path still works on the same file, and still leaves
	// the GBK bytes alone.
	if n, code := editOnce(t, s, p, "omega", "OMEGA", false); n != 1 || code != "" {
		t.Fatalf("ascii edit failed: replaced=%d code=%q", n, code)
	}
	got2, _ := os.ReadFile(p)
	if want := bytes.Replace(orig, []byte("omega"), []byte("OMEGA"), 1); !bytes.Equal(got2, want) {
		t.Fatalf("ascii edit on a GBK file changed other bytes:\n got %q\nwant %q", got2, want)
	}
}

// Ambiguity is refused rather than guessed, and a refused edit leaves the file
// exactly as it was.
func TestEditRefusesAmbiguousAndKeepsFile(t *testing.T) {
	s := newEditServer(t)
	p := filepath.Join(t.TempDir(), "dup.txt")
	orig := []byte("dup one\r\ndup two\n")
	if err := os.WriteFile(p, orig, 0o644); err != nil {
		t.Fatal(err)
	}
	if n, code := editOnce(t, s, p, "dup", "DUP", false); n != 0 || code == "" {
		t.Fatalf("ambiguous edit accepted: replaced=%d code=%q", n, code)
	}
	got, _ := os.ReadFile(p)
	if !bytes.Equal(got, orig) {
		t.Fatalf("refused edit modified the file: %q", got)
	}
	if _, code := editOnce(t, s, p, "nomatch", "x", false); code == "" {
		t.Fatal("missing needle reported success")
	}
	got2, _ := os.ReadFile(p)
	if !bytes.Equal(got2, orig) {
		t.Fatalf("no-match edit modified the file: %q", got2)
	}
}

// GBK files are common here and cannot be edited without help: the needle is
// typed as UTF-8 while the file holds GBK bytes. gbk=true closes that gap by
// encoding the two strings first — the file itself is still replaced byte for
// byte, so other GBK text and the line endings stay exactly as they were.
func TestEditGBKInPlace(t *testing.T) {
	s := newEditServer(t)
	p := filepath.Join(t.TempDir(), "gbk.log")
	orig := mixedFile() // contains 失败 in GBK
	if err := os.WriteFile(p, orig, 0o644); err != nil {
		t.Fatal(err)
	}

	// Without the flag the UTF-8 needle cannot match, and the file is untouched.
	if n, code := editOnce(t, s, p, "失败", "成功", false); n != 0 || code == "" {
		t.Fatalf("without gbk the GBK needle must not match: replaced=%d code=%q", n, code)
	}
	if got, _ := os.ReadFile(p); !bytes.Equal(got, orig) {
		t.Fatal("a failed match modified the file")
	}

	oldB, ok := encodeANSI("失败")
	if !ok {
		t.Skip("this host's ANSI code page cannot represent the test text")
	}
	newB, ok := encodeANSI("成功")
	if !ok {
		t.Skip("this host's ANSI code page cannot represent the test text")
	}
	if n, code := editOnceReq(t, s, proto.EditRequest{Path: p, Old: "失败", New: "成功", GBK: true}); n != 1 || code != "" {
		t.Fatalf("gbk edit failed: replaced=%d code=%q", n, code)
	}
	got, _ := os.ReadFile(p)
	if want := bytes.Replace(orig, oldB, newB, 1); !bytes.Equal(got, want) {
		t.Fatalf("gbk edit changed bytes outside the match:\n got %q\nwant %q", got, want)
	}
	if bytes.Count(got, []byte("\r\n")) != bytes.Count(orig, []byte("\r\n")) {
		t.Error("line endings changed")
	}
}

// The no-match error must point at the option when the file clearly is not
// UTF-8, otherwise the caller has no way to know why a needle that is plainly
// in the file cannot be found.
func TestEditHintsGBKOnNonUTF8File(t *testing.T) {
	s := newEditServer(t)
	p := filepath.Join(t.TempDir(), "gbk.log")
	if err := os.WriteFile(p, mixedFile(), 0o644); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(proto.EditRequest{Path: p, Old: "失败", New: "成功"})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req, err := http.NewRequest(http.MethodPost, "/fs/edit", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	s.fsEdit(rec, req, body)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected a conflict, got %d", rec.Code)
	}
	if msg := rec.Body.String(); !bytes.Contains([]byte(msg), []byte("gbk")) {
		t.Fatalf("no-match message should mention the gbk option on a non-UTF-8 file, got %q", msg)
	}
}

// Text the code page cannot represent is refused rather than written as '?'.
// Writing '?' would be silent data loss; a failed edit is recoverable.
func TestEditGBKRefusesUnrepresentable(t *testing.T) {
	s := newEditServer(t)
	p := filepath.Join(t.TempDir(), "gbk.log")
	orig := mixedFile()
	if err := os.WriteFile(p, orig, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := encodeANSI("📱"); ok {
		t.Skip("this host's ANSI code page can represent the test emoji")
	}
	if n, code := editOnceReq(t, s, proto.EditRequest{Path: p, Old: "失败", New: "📱", GBK: true}); n != 0 || code == "" {
		t.Fatalf("unrepresentable replacement accepted: replaced=%d code=%q", n, code)
	}
	if got, _ := os.ReadFile(p); !bytes.Equal(got, orig) {
		t.Fatal("a refused edit modified the file")
	}
}
