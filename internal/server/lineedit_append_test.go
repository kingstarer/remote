package server

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"remote/internal/proto"
)

// The streamed append must write exactly what the in-memory append wrote and
// report the same counts, for every file shape and text — including a CRLF pair
// that one read ends with "\r" and the next starts with "\n", which only tiny
// chunks produce.
func TestAppendLinesMatchesOldImplementation(t *testing.T) {
	defer func(old int) { appendChunk = old }(appendChunk)
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	for _, chunk := range []int{1, 2, 3, 64 << 10} {
		appendChunk = chunk
		for _, f := range lineEditFiles {
			for _, txt := range lineEditTexts {
				if err := os.WriteFile(path, []byte(f), 0o644); err != nil {
					t.Fatal(err)
				}
				src, err := os.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				req := proto.LineEditRequest{Op: proto.LineOpAppend, Text: txt}
				want, _ := refSpliceLines([]byte(f), req, []byte(txt))
				got, lerr, err := appendLines(path, src, []byte(txt))
				src.Close()
				if lerr != nil || err != nil {
					t.Fatalf("chunk=%d %q + %q: %v %v", chunk, f, txt, lerr, err)
				}
				out, _ := os.ReadFile(path)
				if !bytes.Equal(out, want.out) || got.added != want.added || got.total != want.total || !bytes.Equal(got.eol, want.eol) {
					t.Fatalf("chunk=%d %q + %q:\n got  %q +%d total=%d eol=%q\n want %q +%d total=%d eol=%q",
						chunk, f, txt, out, got.added, got.total, got.eol, want.out, want.added, want.total, want.eol)
				}
				if lo := leftoverTemps(t, dir); len(lo) != 0 {
					t.Fatalf("temp files left behind: %v", lo)
				}
			}
		}
	}

	// append --create on a missing file: no source at all.
	fresh := filepath.Join(dir, "new.txt")
	got, lerr, err := appendLines(fresh, nil, []byte("first\nsecond"))
	want, _ := refSpliceLines(nil, proto.LineEditRequest{Op: proto.LineOpAppend}, []byte("first\nsecond"))
	out, _ := os.ReadFile(fresh)
	if lerr != nil || err != nil || !bytes.Equal(out, want.out) || got.total != want.total {
		t.Fatalf("create: %q total=%d (%v %v), want %q total=%d", out, got.total, lerr, err, want.out, want.total)
	}
}

// Appending to a large file costs a chunk, not a copy of the file.
func TestAppendLinesAllocatesAChunk(t *testing.T) {
	var sb strings.Builder
	for i := 0; sb.Len() < 8<<20; i++ {
		sb.WriteString("2026-09-14 20:00:00 INFO seq=" + strconv.Itoa(i) + "\r\n")
	}
	path := filepath.Join(t.TempDir(), "big.log")
	if err := os.WriteFile(path, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, lerr, err := appendLines(path, src, []byte("appended"))
	runtime.ReadMemStats(&after)
	if lerr != nil || err != nil {
		t.Fatal(lerr, err)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 256<<10 {
		t.Errorf("appending to an 8 MB file allocated %d bytes, want at most %d", got, 256<<10)
	}
}

// A hard lock lets the streamed append read the file but denies the rename. The
// original must survive intact and no temp file may be left beside it, exactly
// as for atomicWrite.
func TestAppendLinesOnHardLockedTargetKeepsTheOriginal(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "locked.txt")
	if err := os.WriteFile(p, []byte("ORIGINAL\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h, ok := holdFileHandle(p)
	if !ok {
		t.Skip("could not take a deny-write handle on this platform")
	}
	defer closeHandle(h)

	src, err := os.Open(p)
	if err != nil {
		t.Fatalf("a hard lock must still allow reading: %v", err)
	}
	defer src.Close()
	if _, lerr, err := appendLines(p, src, []byte("NEW")); lerr != nil || err == nil {
		t.Fatalf("appending to a hard-locked file: lerr=%v err=%v, want a write error", lerr, err)
	}
	if b, _ := os.ReadFile(p); string(b) != "ORIGINAL\r\n" {
		t.Errorf("original was modified: %q", b)
	}
	if lo := leftoverTemps(t, dir); len(lo) != 0 {
		t.Errorf("temp files left behind: %v", lo)
	}
}
