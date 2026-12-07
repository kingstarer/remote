package server

// grepScratchMax bounds what one worker keeps between files. A search reads
// into at most one chunk and joins a carried partial line with the next chunk
// in one and a half; only a line longer than a chunk grows the carry past that,
// and a buffer grown that way is dropped when its file is done rather than kept
// for the rest of the request.
const grepScratchMax = 2 * grepChunkSize

// grepScratch holds the buffers one grep worker reuses from file to file. Over
// thousands of small files, allocating a fresh read buffer and line buffer per
// file was over half of a recursive grep's allocation volume (the rest is
// os.Open itself). A scratch belongs to exactly one goroutine and lives only as
// long as that worker, so nothing it holds outlives the request.
type grepScratch struct {
	read  []byte // read buffer; its length is always set per file
	work  []byte // lineSink.work: carry + chunk
	carry []byte // lineSink.carry: the partial line after the last newline
}

// sizedBuffer returns buf resliced to n bytes, growing it in power-of-two steps
// from 4 KiB so a worker meeting gradually larger files reallocates a handful of
// times instead of once per file.
func sizedBuffer(buf []byte, n int) []byte {
	if cap(buf) >= n {
		return buf[:n]
	}
	c := 4 << 10
	for c < n {
		c <<= 1
	}
	return make([]byte, n, c)
}

// keepable returns b emptied for reuse, or nil when it grew past what a worker
// may keep.
func keepable(b []byte) []byte {
	if cap(b) > grepScratchMax {
		return nil
	}
	return b[:0]
}
