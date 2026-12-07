package server

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	// bytesMaxLen caps one /fs/bytes response.
	bytesMaxLen = 1 << 20 // 1 MB

	// ansiProbeLen is how many leading bytes are inspected to tell text from
	// binary (same heuristic git uses).
	ansiProbeLen = 8000
)

// looksBinary reports whether the head of a file looks binary: a NUL byte is
// decisive, because text files essentially never contain one. Callers must rule
// out a UTF-16 BOM first — UTF-16 text is full of NULs but is not binary.
func looksBinary(head []byte) bool {
	if len(head) > ansiProbeLen {
		head = head[:ansiProbeLen]
	}
	for _, b := range head {
		if b == 0 {
			return true
		}
	}
	return false
}

// hasUTF16BOM reports whether b starts with a UTF-16 byte order mark.
func hasUTF16BOM(b []byte) bool {
	if len(b) < 2 {
		return false
	}
	return (b[0] == 0xFF && b[1] == 0xFE) || (b[0] == 0xFE && b[1] == 0xFF)
}

// clipRange resolves a byte-range request against the file size, clamping to
// maxLen. It returns the 0-based start, how many bytes to read, and whether the
// requested range had to be clipped.
func clipRange(size, from, length, maxLen int64) (int64, int64, bool) {
	if from < 0 {
		from = 0
	}
	if size < 0 {
		size = 0
	}
	avail := size - from
	if avail < 0 {
		avail = 0
	}
	want := length
	if want <= 0 {
		want = avail
	}
	truncated := false
	if want > avail {
		want = avail
		truncated = true
	}
	if maxLen > 0 && want > maxLen {
		want = maxLen
		truncated = true
	}
	return from, want, truncated
}

// hexDump renders data as a classic hex dump (offset, hex bytes, ASCII column),
// with offsets starting at base.
func hexDump(data []byte, base int64) string {
	var sb strings.Builder
	for off := 0; off < len(data); off += 16 {
		row := data[off:min(off+16, len(data))]
		fmt.Fprintf(&sb, "%08x  ", base+int64(off))
		for i := 0; i < 16; i++ {
			if i == 8 {
				sb.WriteByte(' ')
			}
			if i < len(row) {
				fmt.Fprintf(&sb, "%02x ", row[i])
			} else {
				sb.WriteString("   ")
			}
		}
		sb.WriteString(" |")
		for _, b := range row {
			if b >= 0x20 && b < 0x7F {
				sb.WriteByte(b)
			} else {
				sb.WriteByte('.')
			}
		}
		sb.WriteString("|\n")
	}
	return sb.String()
}

// isASCII reports whether b is pure ASCII, which is byte-identical in UTF-8 and
// ANSI — such lines can be matched without any decoding.
func isASCII(b []byte) bool {
	for _, c := range b {
		if c >= 0x80 {
			return false
		}
	}
	return true
}

// bytesDisplay renders one /fs/bytes range: text when it decodes cleanly, and a
// hex dump when it does not (a slice cutting a character in half, or binary
// data). Returning the dump immediately means the caller needs no second
// request, and — unlike the whole-file decoder — it never reads past the
// requested window.
func bytesDisplay(data []byte, start int64, wantHex bool) (content, encoding string) {
	if wantHex {
		return hexDump(data, start), ""
	}
	if utf8.Valid(data) {
		return string(data), "utf-8"
	}
	if text, ok := decodeANSI(data); ok {
		return text, "ansi"
	}
	return hexDump(data, start), "binary"
}
