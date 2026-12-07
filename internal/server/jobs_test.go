package server

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// shortReaderAt models the two ways a read can come up short: the file shrank
// between the stat and the read (the caller asks for more than len(data)), and
// a source that hands back only part of what it was asked for. os.File hides
// both on a local disk, so they have to be injected to stay testable.
type shortReaderAt struct {
	data []byte
	want int // most bytes one ReadAt may return; 0 => no limit
}

func (s *shortReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(s.data)) {
		return 0, io.EOF
	}
	n := len(p)
	if s.want > 0 && n > s.want {
		n = s.want
	}
	if rest := int64(len(s.data)) - off; int64(n) > rest {
		n = int(rest)
	}
	copy(p[:n], s.data[off:off+int64(n)])
	return n, nil
}

// stallingReaderAt never makes progress and never reports EOF — the pathological
// case that would spin a naive read loop forever.
type stallingReaderAt struct{}

func (stallingReaderAt) ReadAt(p []byte, off int64) (int, error) { return 0, nil }

// A short read must yield the bytes that actually arrived, never a full-size
// buffer whose tail is zero-filled: that tail is streamed to the client as
// NUL garbage appended to the job output.
func TestReadChunkShortReadIsNotPadded(t *testing.T) {
	data := []byte(strings.Repeat("A", 10))
	r := &shortReaderAt{data: data, want: 3}

	// The caller believes the file holds 100 bytes; it holds 10.
	buf, next := readChunk(r, 100, 0)
	if len(buf) != 10 {
		t.Fatalf("readChunk returned %d bytes for a 10-byte file; the tail is NUL padding", len(buf))
	}
	if strings.Count(string(buf), "\x00") != 0 {
		t.Fatalf("returned buffer carries NUL bytes: %q", buf)
	}
	if string(buf) != strings.Repeat("A", 10) {
		t.Fatalf("returned %q", buf)
	}
	// The offset advances by what was read, so the next poll resumes at the
	// first byte not yet handed out instead of skipping the gap.
	if next != 10 {
		t.Fatalf("next offset = %d, want 10", next)
	}
}

// A source that returns nothing while claiming more data is available must not
// spin the caller: the offset stays put and the buffer stays empty.
func TestReadChunkNoProgress(t *testing.T) {
	buf, next := readChunk(stallingReaderAt{}, 6, 0)
	if len(buf) != 0 {
		t.Fatalf("got %q, want nothing", buf)
	}
	if next != 0 {
		t.Fatalf("next offset moved to %d despite reading nothing", next)
	}
}

func TestReadChunkBounds(t *testing.T) {
	data := []byte("0123456789")
	cases := []struct {
		name     string
		size, in int64
		wantLen  int
		wantNext int64
	}{
		{"past the end", 10, 99, 0, 10},
		{"exactly at the end", 10, 10, 0, 10},
		{"negative offset", 10, -5, 0, 10},
		{"middle", 10, 4, 6, 10},
	}
	for _, c := range cases {
		buf, next := readChunk(&shortReaderAt{data: data, want: 1 << 20}, c.size, c.in)
		if len(buf) != c.wantLen || next != c.wantNext {
			t.Errorf("%s: len=%d next=%d, want len=%d next=%d", c.name, len(buf), next, c.wantLen, c.wantNext)
		}
	}
}

// One poll never returns more than the chunk cap, however large the file.
func TestReadChunkCap(t *testing.T) {
	big := &shortReaderAt{data: make([]byte, 4<<20), want: 1 << 20}
	buf, next := readChunk(big, 4<<20, 0)
	if len(buf) != jobChunkCap {
		t.Fatalf("len=%d, want jobChunkCap=%d", len(buf), jobChunkCap)
	}
	if next != int64(jobChunkCap) {
		t.Fatalf("next=%d", next)
	}
}

// The real-file path is unchanged: a local file is delivered whole, up to cap.
func TestReadFromRealFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.log")
	want := "line one\nline two\n中文行\n"
	if err := os.WriteFile(path, []byte(want), 0o600); err != nil {
		t.Fatal(err)
	}
	buf, size, next := readFrom(path, 0)
	if string(buf) != want {
		t.Fatalf("got %q, want %q", buf, want)
	}
	if size != int64(len(want)) || next != size {
		t.Fatalf("size=%d next=%d, want %d", size, next, len(want))
	}
	// A missing file reports no data and leaves the offset untouched.
	if buf, size, next := readFrom(filepath.Join(dir, "absent.log"), 7); buf != nil || size != 0 || next != 7 {
		t.Fatalf("missing file: buf=%q size=%d next=%d", buf, size, next)
	}
}
