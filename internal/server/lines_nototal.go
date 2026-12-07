package server

import (
	"bytes"
	"errors"
	"io"
	"unicode/utf8"

	"remote/internal/proto"
)

// --no-total: head, tail and range on a log of any size.
//
// The default /fs/lines reads the whole file, because the response carries the
// total line count and because only whole bytes can be decoded reliably as
// ANSI/GBK or UTF-16 — which is why it refuses files over linesCap. Asked to
// skip the total, it can read just around the window instead: head and range
// read forward and stop once the last requested line is complete; tail reads
// backward from the end, one chunk at a time, until it has passed enough
// newlines. Line numbers and the total that the read did not reach come back as
// proto.LinesUnknown.
//
// Only UTF-8 (with or without BOM) is read this way. A UTF-16 BOM, a NUL byte
// or invalid UTF-8 in the window makes linesNoTotal report not-ok, and the
// handler either falls back to the whole-file decoder or, for a file too large
// for it, refuses — never returns the bytes as if they were UTF-8.

// linesNoTotalChunk is the read size; a variable so tests can put multi-byte
// characters, CRLF pairs and the BOM across chunk boundaries.
var linesNoTotalChunk = 64 << 10

// errLinesWindowTooLarge means the requested lines alone exceed the response
// cap, however little of the file had to be read to find them.
var errLinesWindowTooLarge = errors.New("requested lines exceed the response cap")

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// linesNoTotal resolves req from the bytes around its window. ok=false means
// the text is not plain UTF-8 and nothing was resolved; maxWindow bounds the
// bytes of the lines returned. The caller fills in Path.
func linesNoTotal(r io.ReaderAt, size int64, req proto.LinesRequest, maxWindow int) (proto.LinesResponse, bool, error) {
	head := make([]byte, min(size, 3))
	if _, err := r.ReadAt(head, 0); err != nil && err != io.EOF {
		return proto.LinesResponse{}, false, err
	}
	if bytes.HasPrefix(head, []byte{0xFF, 0xFE}) || bytes.HasPrefix(head, []byte{0xFE, 0xFF}) {
		return proto.LinesResponse{}, false, nil
	}
	start, enc := int64(0), "utf-8"
	if bytes.HasPrefix(head, utf8BOM) {
		start, enc = int64(len(utf8BOM)), "utf-8-bom"
	}
	resp := proto.LinesResponse{Encoding: enc}

	n := req.N
	if n <= 0 {
		n = linesDefaultN
	}
	var from, to int
	switch req.Mode {
	case proto.LinesTail:
		win, total, err := backwardWindow(r, start, size, n, maxWindow)
		if err != nil {
			return proto.LinesResponse{}, false, err
		}
		if !plainText(win) {
			return proto.LinesResponse{}, false, nil
		}
		resp.Total, resp.From, resp.To = total, proto.LinesUnknown, proto.LinesUnknown
		switch total {
		case 0:
			resp.From, resp.To = 0, 0
			return resp, true, nil
		case proto.LinesUnknown:
		default: // the scan reached the start: the window is the whole file
			resp.From, resp.To = 1, total
		}
		resp.Content = joinLines(win)
		return resp, true, nil
	case proto.LinesHead:
		from, to = 1, n
	case proto.LinesRange:
		from, to = max(req.From, 1), req.To
		if to > 0 && from > to {
			resp.Total = proto.LinesUnknown
			return resp, true, nil
		}
	}
	win, last, total, err := forwardWindow(r, start, size, from, to, maxWindow)
	if err != nil {
		return proto.LinesResponse{}, false, err
	}
	if !plainText(win) {
		return proto.LinesResponse{}, false, nil
	}
	resp.Total = total
	if last == 0 {
		return resp, true, nil
	}
	resp.From, resp.To, resp.Content = from, last, joinLines(win)
	return resp, true, nil
}

// plainText is what the fast path may hand out as UTF-8: valid, and free of the
// NUL bytes that give away UTF-16 without a BOM or a binary file.
func plainText(b []byte) bool {
	return utf8.Valid(b) && bytes.IndexByte(b, 0) < 0
}

// forwardWindow reads from off and returns the bytes of lines from..to (to <= 0
// means through the end) without the newline ending the last of them, plus the
// number of that last line (0 when from is past the end). It stops once line to
// is complete, so total is the file's line count only when the read reached the
// end of the file, and proto.LinesUnknown otherwise.
func forwardWindow(r io.ReaderAt, off, size int64, from, to, maxWindow int) ([]byte, int, int, error) {
	buf := make([]byte, linesNoTotalChunk)
	var win []byte
	line := 1 // the line the next byte belongs to
	inWindow := from == 1
	endsWithNewline := true // an empty file has no partial last line
	for off < size {
		n, err := r.ReadAt(buf[:min(int64(len(buf)), size-off)], off)
		if n == 0 {
			if err == nil {
				err = io.ErrNoProgress
			}
			return nil, 0, 0, err
		}
		off += int64(n)
		chunk := buf[:n]
		endsWithNewline = chunk[n-1] == '\n'
		for len(chunk) > 0 {
			i := bytes.IndexByte(chunk, '\n')
			if i < 0 {
				if inWindow {
					win = append(win, chunk...)
				}
				break
			}
			if inWindow {
				if line == to {
					if win = append(win, chunk[:i]...); len(win) > maxWindow {
						return nil, 0, 0, errLinesWindowTooLarge
					}
					return win, to, proto.LinesUnknown, nil
				}
				win = append(win, chunk[:i+1]...)
			}
			line++
			if line == from {
				inWindow = true
			}
			chunk = chunk[i+1:]
		}
		if len(win) > maxWindow {
			return nil, 0, 0, errLinesWindowTooLarge
		}
	}
	total := line
	if endsWithNewline {
		total-- // a final newline ends the last line rather than starting one
	}
	if from > total {
		return nil, 0, total, nil
	}
	if endsWithNewline && len(win) > 0 {
		win = win[:len(win)-1]
	}
	return win, total, total, nil
}

// backwardWindow returns the bytes of the last n lines of [start, size) without
// the file's final newline. It reads backward from the end and stops at the
// newline before the first of them, so total is the line count only when the
// scan reached start, and proto.LinesUnknown otherwise.
func backwardWindow(r io.ReaderAt, start, size int64, n, maxWindow int) ([]byte, int, error) {
	if size <= start {
		return nil, 0, nil
	}
	end := size
	last := make([]byte, 1)
	if _, err := r.ReadAt(last, size-1); err != nil && err != io.EOF {
		return nil, 0, err
	}
	if last[0] == '\n' {
		end-- // the final newline ends the last line; it does not start another
	}
	buf := make([]byte, linesNoTotalChunk)
	winStart, found := start, 0
scan:
	for pos := end; pos > start; {
		blk := min(int64(len(buf)), pos-start)
		pos -= blk
		if _, err := r.ReadAt(buf[:blk], pos); err != nil && err != io.EOF {
			return nil, 0, err
		}
		for b := buf[:blk]; ; {
			i := bytes.LastIndexByte(b, '\n')
			if i < 0 {
				break
			}
			if found++; found == n {
				winStart = pos + int64(i) + 1
				break scan
			}
			b = b[:i]
		}
		if end-pos > int64(maxWindow) {
			return nil, 0, errLinesWindowTooLarge // the window starts before pos
		}
	}
	if end-winStart > int64(maxWindow) {
		return nil, 0, errLinesWindowTooLarge
	}
	win := make([]byte, end-winStart)
	if _, err := r.ReadAt(win, winStart); err != nil && err != io.EOF {
		return nil, 0, err
	}
	if found == n {
		return win, proto.LinesUnknown, nil
	}
	return win, bytes.Count(win, []byte{'\n'}) + 1, nil
}
