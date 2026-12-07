package server

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// refReadFilePrefix is the body fsCat used to run: read the whole file, then cut
// it down to the cap. It stays here so the streamed version can be proven to
// return the same bytes and the same truncation flag.
func refReadFilePrefix(t testing.TB, path string, limit int) ([]byte, bool) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reference read: %v", err)
	}
	truncated := false
	if len(raw) > limit {
		raw = raw[:limit]
		truncated = true
	}
	return raw, truncated
}

// patternBytes builds a deterministic body whose every offset is recognisable,
// so a wrong start offset or a dropped tail shows up as a byte mismatch rather
// than as a plausible-looking string.
func patternBytes(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i % 251) // a prime modulus, so the cycle never lines up with round limits
	}
	return b
}

func TestReadFilePrefixMatchesWholeFileRead(t *testing.T) {
	cases := []struct {
		name      string
		size, cap int
	}{
		{"empty file", 0, 1024},
		{"smaller than cap", 100, 1024},
		{"exactly the cap", 1024, 1024},
		{"one past the cap", 1025, 1024},
		{"far past the cap", 5000, 1024},
		{"zero cap", 100, 0},
		{"zero cap empty file", 0, 0},
	}
	for _, c := range cases {
		dir := t.TempDir()
		path := filepath.Join(dir, "body.txt")
		if err := os.WriteFile(path, patternBytes(c.size), 0o644); err != nil {
			t.Fatal(err)
		}
		want, wantTrunc := refReadFilePrefix(t, path, c.cap)
		got, gotTrunc, err := readFilePrefix(path, int64(c.cap))
		if err != nil {
			t.Fatalf("%s: readFilePrefix: %v", c.name, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: content differs (got %d bytes, want %d)", c.name, len(got), len(want))
		}
		if gotTrunc != wantTrunc {
			t.Errorf("%s: truncated = %v, want %v", c.name, gotTrunc, wantTrunc)
		}
	}
}

// An unreadable path must still fail the request, exactly as the whole-file read
// did, so the handler keeps returning its 400.
func TestReadFilePrefixUnreadablePath(t *testing.T) {
	if _, _, err := readFilePrefix(filepath.Join(t.TempDir(), "absent.txt"), 16); err == nil {
		t.Fatal("missing file must return an error")
	}
}

// The win is bounded reads: the streamed version must not scale with file size.
// Run with -benchmem to see the allocation drop; SetBytes reports throughput in
// terms of the capped prefix that is actually transferred.
func benchCatPrefix(b *testing.B, streamed bool) {
	dir := b.TempDir()
	path := filepath.Join(dir, "big.log")
	if err := os.WriteFile(path, patternBytes(32<<20), 0o644); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(catCap)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if streamed {
			if _, _, err := readFilePrefix(path, catCap); err != nil {
				b.Fatal(err)
			}
			continue
		}
		refReadFilePrefix(b, path, catCap)
	}
}

func BenchmarkCatPrefixWholeFile(b *testing.B) { benchCatPrefix(b, false) }
func BenchmarkCatPrefixStreamed(b *testing.B)  { benchCatPrefix(b, true) }
