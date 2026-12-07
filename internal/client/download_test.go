package client

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// errReader yields some bytes and then fails, which is what a connection cut
// mid-body looks like to io.ReadAll.
type errReader struct {
	data []byte
	err  error
}

func (r *errReader) Read(p []byte) (int, error) {
	if len(r.data) > 0 {
		n := copy(p, r.data)
		r.data = r.data[n:]
		return n, nil
	}
	return 0, r.err
}

func (r *errReader) Close() error { return nil }

// A body cut short must never be handed back as a complete result: the caller
// would write a truncated file and report success.
func TestReadBodyRefusesAShortRead(t *testing.T) {
	resp := &http.Response{
		StatusCode: 200,
		Body:       &errReader{data: []byte("half a fi"), err: errors.New("connection reset")},
	}
	if _, err := readBody(resp); err == nil {
		t.Fatal("a body that errors mid-read must be an error")
	} else if !strings.Contains(err.Error(), "truncated") {
		t.Errorf("error should say the body was truncated, got: %v", err)
	}
}

func TestReadBodyAcceptsACompleteBody(t *testing.T) {
	resp := &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("all of it"))}
	got, err := readBody(resp)
	if err != nil {
		t.Fatalf("readBody: %v", err)
	}
	if string(got) != "all of it" {
		t.Errorf("got %q", got)
	}
}

func digestOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// The digest is the only evidence the transfer completed. Accepting its absence
// made a short body indistinguishable from a short file.
func TestVerifyDigestRequiresADigest(t *testing.T) {
	got := digestOf([]byte("hello"))

	if err := verifyDigest("", got); err == nil {
		t.Error("a download with no digest must fail")
	} else if !strings.Contains(err.Error(), "digest") {
		t.Errorf("error should name the missing digest: %v", err)
	}
	if err := verifyDigest(digestOf([]byte("something else")), got); err == nil {
		t.Error("a wrong digest must fail")
	}
	if err := verifyDigest(got, got); err != nil {
		t.Errorf("a matching digest must pass: %v", err)
	}
}

func acceptAll(string) error { return nil }

// A failed write must leave whatever was already there untouched, and must not
// litter the directory — the same lesson the server side learned. A download
// fails in three places: reading the body, the digest check, and the rename.
func TestWriteFileAtomicKeepsTheOldFileWhenItFails(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "sub", "f.bin")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("ORIGINAL"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := writeFileAtomic(target, &errReader{data: []byte("half a fi"), err: errors.New("connection reset")}, acceptAll); err == nil {
		t.Error("a body cut short must fail the write")
	}
	if _, err := writeFileAtomic(target, strings.NewReader("NEW"), func(string) error { return errors.New("digest rejected") }); err == nil {
		t.Error("a rejected digest must fail the write")
	}
	// A directory where the file should go makes the rename fail.
	blocker := filepath.Join(dir, "blocked")
	if err := os.MkdirAll(blocker, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := writeFileAtomic(blocker, strings.NewReader("NEW"), acceptAll); err == nil {
		t.Error("writing over a directory should fail")
	}

	for _, d := range []string{dir, filepath.Dir(target)} {
		if got := leftovers(t, d); len(got) != 0 {
			t.Errorf("failed write littered %s: %v", d, got)
		}
	}
	if b, _ := os.ReadFile(target); string(b) != "ORIGINAL" {
		t.Errorf("existing target was disturbed: %q", b)
	}
}

func TestWriteFileAtomicReplacesAndCreates(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "deep", "f.bin")

	if _, err := writeFileAtomic(p, strings.NewReader("FIRST"), acceptAll); err != nil {
		t.Fatalf("create: %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != "FIRST" {
		t.Errorf("got %q", b)
	}
	var seen string
	n, err := writeFileAtomic(p, strings.NewReader("SECOND"), func(sum string) error { seen = sum; return nil })
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	if n != int64(len("SECOND")) {
		t.Errorf("reported %d bytes, want %d", n, len("SECOND"))
	}
	if seen != digestOf([]byte("SECOND")) {
		t.Errorf("accept saw digest %q, want the digest of what was written", seen)
	}
	if b, _ := os.ReadFile(p); string(b) != "SECOND" {
		t.Errorf("got %q", b)
	}
	if got := leftovers(t, filepath.Dir(p)); len(got) != 0 {
		t.Errorf("temp files left behind: %v", got)
	}
}

func leftovers(t *testing.T, dir string) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, ".remote-dl-*"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}
