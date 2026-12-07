package server

import (
	"bytes"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"remote/internal/proto"
)

// refSpliceLines is the line edit as fsLineEdit used to do it: split the file
// into terminator-keeping lines, rebuild the output by appending, and count the
// output's lines by splitting it again. It is the oracle spliceLines is held to,
// byte for byte, including the errors.
func refSpliceLines(data []byte, req proto.LineEditRequest, text []byte) (lineEditResult, *lineEditError) {
	lines := refSplitKeepEnds(data)
	n := len(lines)
	from, to := req.From, req.To
	if to == 0 {
		to = from
	}
	ranged := req.Op == proto.LineOpDelete || req.Op == proto.LineOpReplace
	if req.Op == proto.LineOpInsert || ranged {
		if from < 1 || from > n {
			return lineEditResult{}, &lineEditError{409, "line " + strconv.Itoa(from) + " is out of range (file has " + strconv.Itoa(n) + " lines)"}
		}
	}
	if ranged && (to < from || to > n) {
		return lineEditResult{}, &lineEditError{409, "range " + strconv.Itoa(from) + ".." + strconv.Itoa(to) + " is out of range (file has " + strconv.Itoa(n) + " lines)"}
	}
	var out []byte
	var added, removed int
	var eol []byte
	switch req.Op {
	case proto.LineOpInsert:
		anchor := from - 1
		eol = eolOf(lines[anchor])
		if eol == nil {
			eol = refPrevailingEOL(lines)
			lines[anchor] = append(append([]byte{}, lines[anchor]...), eol...)
		}
		block, cnt := buildLines(text, eol)
		added = cnt
		at := anchor + 1
		if req.Before {
			at = anchor
		}
		for i := 0; i < at; i++ {
			out = append(out, lines[i]...)
		}
		out = append(out, block...)
		for i := at; i < len(lines); i++ {
			out = append(out, lines[i]...)
		}
	case proto.LineOpDelete:
		removed = to - from + 1
		for i := 0; i < len(lines); i++ {
			if i >= from-1 && i <= to-1 {
				continue
			}
			out = append(out, lines[i]...)
		}
	case proto.LineOpReplace:
		eol = eolOf(lines[from-1])
		if eol == nil {
			eol = refPrevailingEOL(lines)
		}
		block, cnt := buildLines(text, eol)
		added, removed = cnt, to-from+1
		for i := 0; i < from-1; i++ {
			out = append(out, lines[i]...)
		}
		out = append(out, block...)
		for i := to; i < len(lines); i++ {
			out = append(out, lines[i]...)
		}
	case proto.LineOpAppend:
		eol = refPrevailingEOL(lines)
		out = append(out, data...)
		if n > 0 && eolOf(lines[n-1]) == nil {
			out = append(out, eol...)
		}
		block, cnt := buildLines(text, eol)
		added = cnt
		out = append(out, block...)
	default:
		return lineEditResult{}, &lineEditError{400, "unknown op " + req.Op + " (insert|delete|replace|append)"}
	}
	if added == 0 {
		eol = nil
	}
	return lineEditResult{out: out, added: added, removed: removed, total: len(refSplitKeepEnds(out)), eol: eol}, nil
}

func refSplitKeepEnds(data []byte) [][]byte {
	var out [][]byte
	start := 0
	for i := 0; i < len(data); i++ {
		if data[i] == '\n' {
			out = append(out, data[start:i+1])
			start = i + 1
		}
	}
	if start < len(data) {
		out = append(out, data[start:])
	}
	return out
}

func refPrevailingEOL(lines [][]byte) []byte {
	crlf, lf := 0, 0
	for _, l := range lines {
		switch string(eolOf(l)) {
		case "\r\n":
			crlf++
		case "\n":
			lf++
		}
	}
	if crlf > lf {
		return []byte("\r\n")
	}
	return []byte("\n")
}

var lineEditFiles = []string{
	"", "a", "a\n", "a\r\n", "\n", "\r\n", "\n\n", "a\nb", "a\r\nb", "a\nb\n", "a\r\nb\r\n",
	mixedEOL, "alpha\r\nbeta\ngamma\r\ndelta\n", "x\r\ny\r\nz\n", "cr\ronly\n", "a\n\r\n\nb",
	"l1\nl2\nl3\nl4\nl5\nl6\n", "c1\r\nc2\r\nc3\nc4",
}

var lineEditTexts = []string{"", "x", "a\nb", "a\r\nb\r\n", "\n", "\r\n", "tail\n\n"}

// Exhaustive equality with the old implementation over files mixing CRLF, LF,
// lone CR and missing final terminators, every op that addresses existing lines
// (append has its own test), every line address around the valid range, both
// insert directions and awkward texts.
func TestSpliceLinesMatchesOldImplementation(t *testing.T) {
	files, texts := lineEditFiles, lineEditTexts
	ops := []string{proto.LineOpInsert, proto.LineOpDelete, proto.LineOpReplace, "bogus"}
	cases := 0
	for _, f := range files {
		n := len(refSplitKeepEnds([]byte(f)))
		for _, op := range ops {
			for from := -1; from <= n+2; from++ {
				for to := -1; to <= n+2; to++ {
					for _, before := range []bool{false, true} {
						for _, txt := range texts {
							req := proto.LineEditRequest{Op: op, From: from, To: to, Before: before, Text: txt}
							want, wantErr := refSpliceLines([]byte(f), req, []byte(txt))
							got, gotErr := spliceLines([]byte(f), req, []byte(txt))
							cases++
							if (wantErr == nil) != (gotErr == nil) || (wantErr != nil && *wantErr != *gotErr) {
								t.Fatalf("%q %+v: error %v, want %v", f, req, gotErr, wantErr)
							}
							if wantErr != nil {
								continue
							}
							if !bytes.Equal(got.out, want.out) || got.added != want.added || got.removed != want.removed ||
								got.total != want.total || !bytes.Equal(got.eol, want.eol) {
								t.Fatalf("%q %+v:\n got  %q +%d -%d total=%d eol=%q\n want %q +%d -%d total=%d eol=%q",
									f, req, got.out, got.added, got.removed, got.total, got.eol,
									want.out, want.added, want.removed, want.total, want.eol)
							}
						}
					}
				}
			}
		}
	}
	if cases < 10000 {
		t.Fatalf("only %d cases ran", cases)
	}
}

// An insert, delete or replace costs about one copy of the result, not a split
// of the whole file plus a growing output buffer plus a second split to count
// its lines.
func TestSpliceLinesAllocatesAboutTheOutput(t *testing.T) {
	var sb strings.Builder
	for i := 0; sb.Len() < 1<<20; i++ {
		sb.WriteString("2026-09-14 20:00:00 INFO seq=" + strconv.Itoa(i) + "\r\n")
	}
	data := []byte(sb.String())
	for _, req := range []proto.LineEditRequest{
		{Op: proto.LineOpInsert, From: 10000, Text: "inserted"},
		{Op: proto.LineOpDelete, From: 10000, To: 10010},
		{Op: proto.LineOpReplace, From: 10000, To: 10001, Text: "replaced"},
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		res, lerr := spliceLines(data, req, []byte(req.Text))
		runtime.ReadMemStats(&after)
		if lerr != nil {
			t.Fatalf("%+v: %v", req, lerr)
		}
		if got, limit := after.TotalAlloc-before.TotalAlloc, uint64(len(res.out))+64<<10; got > limit {
			t.Errorf("%s allocated %d bytes for a %d-byte result, want at most %d", req.Op, got, len(res.out), limit)
		}
	}
}
