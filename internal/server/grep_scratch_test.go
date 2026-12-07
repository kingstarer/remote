package server

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

// One worker reuses its buffers across files, so nothing may leak from one file
// into the next. A search that stops at the hit cap leaves the partial line after
// its last newline in the carry, and a line longer than a chunk grows the carry
// past its usual size; both are followed by files that would show the leak.
func TestGrepScratchReuseMatchesFreshBuffers(t *testing.T) {
	m := testMatcher(t, "ERROR|tail", false)
	long := append(bytes.Repeat([]byte("x"), 3*grepChunkSize), []byte("tail ERROR\n")...)
	files := [][]byte{
		[]byte("one\nERROR two\nunterminated tail"),
		[]byte("ERROR first line\nsecond\n"),
		long,
		[]byte("tail\n"),
		[]byte(""),
		[]byte("ERROR\r\nno newline at end"),
		[]byte("x\x00binary ERROR\n"),
		[]byte("last ERROR\n"),
		[]byte("ERROR a\nERROR b, cut off by the cap"),
		[]byte("tail\n"),
	}
	var sc grepScratch
	for _, max := range []int{0, 1} {
		for _, bufSize := range []int{1, 7, 64, grepChunkSize} {
			for i, data := range files {
				if len(data) > grepChunkSize && bufSize < grepChunkSize {
					// Joining the carry with every tiny chunk is quadratic in the
					// line length, on fresh buffers as much as reused ones.
					continue
				}
				want, wantTrunc, wantErr := grepStreamOpts(bytes.NewReader(data), m, max, grepOptions{bufSize: bufSize})
				got, gotTrunc, gotErr := grepStreamOpts(bytes.NewReader(data), m, max, grepOptions{bufSize: bufSize, scratch: &sc})
				if !reflect.DeepEqual(got, want) || gotTrunc != wantTrunc || gotErr != wantErr {
					t.Fatalf("max=%d bufSize=%d file %d: reused scratch gave %#v %v %v, fresh buffers %#v %v %v",
						max, bufSize, i, got, gotTrunc, gotErr, want, wantTrunc, wantErr)
				}
				if cap(sc.read) > grepScratchMax || cap(sc.work) > grepScratchMax || cap(sc.carry) > grepScratchMax {
					t.Fatalf("bufSize=%d file %d: scratch kept read=%d work=%d carry=%d bytes, over the %d bound",
						bufSize, i, cap(sc.read), cap(sc.work), cap(sc.carry), grepScratchMax)
				}
			}
		}
	}
}

// With a warmed scratch, searching another small file allocates nothing. Before
// it, every file paid for a read buffer and a line buffer, which was most of a
// recursive grep's allocation volume over many small files.
func TestGrepScratchAvoidsPerFileBuffers(t *testing.T) {
	m := testMatcher(t, "zombie-queue", false)
	data := []byte(strings.Repeat("filler line 1234\n", 40))
	var sc grepScratch
	r := bytes.NewReader(data)
	opts := grepOptions{bufSize: len(data), scratch: &sc}
	_, _, _ = grepStreamOpts(r, m, grepMaxHits, opts)
	allocs := testing.AllocsPerRun(200, func() {
		r.Reset(data)
		_, _, _ = grepStreamOpts(r, m, grepMaxHits, opts)
	})
	if allocs != 0 {
		t.Errorf("searching a small file with a warmed scratch allocated %.1f times, want 0", allocs)
	}
}
