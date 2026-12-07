package server

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"remote/internal/proto"
)

// lineEditResult is what a line edit produced: the new file bytes and what the
// response reports about them.
type lineEditResult struct {
	out            []byte
	added, removed int
	total          int    // lines in out
	eol            []byte // terminator given to the added lines; nil when none were added
}

// lineEditError is an edit the request cannot have, with the status to answer.
type lineEditError struct {
	status int
	msg    string
}

// spliceLines applies insert, delete or replace to data; append goes through
// appendLines, which never holds the file in memory. Bytes outside the affected
// lines are copied untouched, terminators included.
//
// It locates the affected lines by byte offset rather than splitting the whole
// file into lines, sizes the output exactly, and derives the result's line
// count from the input's and the edit's instead of splitting the output again.
// On a 32 MB file that was the difference between one copy of the result and
// seven to twelve times the file size in allocations for a one-line change.
func spliceLines(data []byte, req proto.LineEditRequest, text []byte) (lineEditResult, *lineEditError) {
	n := countLines(data)
	from, to := req.From, req.To
	if to == 0 {
		to = from
	}
	ranged := req.Op == proto.LineOpDelete || req.Op == proto.LineOpReplace
	if req.Op == proto.LineOpInsert || ranged {
		if from < 1 || from > n {
			return lineEditResult{}, &lineEditError{http.StatusConflict,
				"line " + strconv.Itoa(from) + " is out of range (file has " + strconv.Itoa(n) + " lines)"}
		}
	}
	if ranged && (to < from || to > n) {
		return lineEditResult{}, &lineEditError{http.StatusConflict,
			"range " + strconv.Itoa(from) + ".." + strconv.Itoa(to) + " is out of range (file has " + strconv.Itoa(n) + " lines)"}
	}

	var res lineEditResult
	switch req.Op {
	case proto.LineOpInsert:
		start := lineStartOffset(data, from)
		end := nextLineOffset(data, start)
		eol := eolOf(data[start:end])
		var fix []byte
		if eol == nil {
			// The anchor is a final line with no terminator: give it one, or the
			// inserted text would be glued onto the end of it.
			eol = prevailingEOL(data)
			fix = eol
		}
		block, cnt := buildLines(text, eol)
		out := make([]byte, 0, len(data)+len(fix)+len(block))
		if req.Before {
			out = append(out, data[:start]...)
			out = append(out, block...)
			out = append(out, data[start:]...)
			out = append(out, fix...)
		} else {
			out = append(out, data[:end]...)
			out = append(out, fix...)
			out = append(out, block...)
			out = append(out, data[end:]...)
		}
		res = lineEditResult{out: out, added: cnt, total: n + cnt, eol: eol}
	case proto.LineOpDelete:
		start := lineStartOffset(data, from)
		end := advanceLines(data, start, to-from+1)
		out := make([]byte, 0, len(data)-(end-start))
		out = append(append(out, data[:start]...), data[end:]...)
		res = lineEditResult{out: out, removed: to - from + 1, total: n - (to - from + 1)}
	case proto.LineOpReplace:
		start := lineStartOffset(data, from)
		eol := eolOf(data[start:nextLineOffset(data, start)])
		if eol == nil {
			eol = prevailingEOL(data)
		}
		end := advanceLines(data, start, to-from+1)
		block, cnt := buildLines(text, eol)
		out := make([]byte, 0, len(data)-(end-start)+len(block))
		out = append(append(append(out, data[:start]...), block...), data[end:]...)
		removed := to - from + 1
		res = lineEditResult{out: out, added: cnt, removed: removed, total: n - removed + cnt, eol: eol}
	default:
		return lineEditResult{}, &lineEditError{http.StatusBadRequest,
			"unknown op " + req.Op + " (insert|delete|replace|append)"}
	}
	return res, nil
}

// nextLineOffset returns the offset just past the line starting at start, its
// terminator included.
func nextLineOffset(data []byte, start int) int {
	if i := bytes.IndexByte(data[start:], '\n'); i >= 0 {
		return start + i + 1
	}
	return len(data)
}

// advanceLines returns the offset k lines past off.
func advanceLines(data []byte, off, k int) int {
	for ; k > 0 && off < len(data); k-- {
		off = nextLineOffset(data, off)
	}
	return off
}

// prevailingEOL reports the terminator most lines use. It is consulted only when
// there is no neighbouring line to copy from; LF wins ties so a brand new file
// does not acquire CRLF by accident. A "\r\n" can only be a CRLF line ending, so
// counting the two byte patterns gives the same answer as classifying each line.
func prevailingEOL(data []byte) []byte {
	crlf := bytes.Count(data, []byte("\r\n"))
	if lf := bytes.Count(data, []byte{'\n'}) - crlf; crlf > lf {
		return []byte("\r\n")
	}
	return []byte("\n")
}

// appendChunk is the copy buffer for appendLines; a variable so tests can split
// a CRLF pair across two reads.
var appendChunk = 64 << 10

// appendLines appends text to the file at path without reading it into memory:
// src (nil when append --create makes a new file) is copied into a sibling temp
// file while its line endings are counted, the new lines follow, and the temp
// file is renamed over path. The bytes and the reported counts are exactly what
// splicing in memory produced (TestAppendLinesMatchesOldImplementation), for one
// chunk of memory instead of two copies of the file: on a 32 MB file, 64 MiB
// allocated before and 67 KiB after, and no slower.
//
// A failure to read src is the request's problem and comes back as a
// lineEditError; a failure to write or replace the file is the server's and
// comes back as a plain error. Either way the temp file is removed and path is
// left as it was.
func appendLines(path string, src *os.File, text []byte) (lineEditResult, *lineEditError, error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".remote-tmp-*")
	if err != nil {
		return lineEditResult{}, nil, err
	}
	name := tmp.Name()
	discard := func() {
		tmp.Close()
		os.Remove(name)
	}
	var crlf, newlines, size int64
	var last byte
	if src != nil {
		buf := make([]byte, appendChunk)
		for {
			n, rerr := src.Read(buf)
			if n > 0 {
				chunk := buf[:n]
				if last == '\r' && chunk[0] == '\n' {
					crlf++ // a CRLF split across two reads
				}
				crlf += int64(bytes.Count(chunk, []byte("\r\n")))
				newlines += int64(bytes.Count(chunk, []byte{'\n'}))
				last, size = chunk[n-1], size+int64(n)
				if _, err := tmp.Write(chunk); err != nil {
					discard()
					return lineEditResult{}, nil, err
				}
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				discard()
				return lineEditResult{}, &lineEditError{http.StatusBadRequest, rerr.Error()}, nil
			}
		}
		// Windows refuses to rename over a file that is still open.
		src.Close()
	}
	// prevailingEOL's rule, counted across reads: LF wins ties.
	eol := []byte("\n")
	if crlf > newlines-crlf {
		eol = []byte("\r\n")
	}
	lines := int(newlines)
	var fix []byte
	if size > 0 && last != '\n' {
		// The file does not end with a newline: start the appended text on a
		// line of its own instead of extending the last one.
		fix = eol
		lines++
	}
	block, cnt := buildLines(text, eol)
	if _, err := tmp.Write(append(fix, block...)); err != nil {
		discard()
		return lineEditResult{}, nil, err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return lineEditResult{}, nil, err
	}
	// atomicWrite's replace: the target is never deleted first.
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return lineEditResult{}, nil, err
	}
	return lineEditResult{added: cnt, total: lines + cnt, eol: eol}, nil, nil
}
