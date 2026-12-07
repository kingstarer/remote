package server

import (
	"runtime"
	"strings"
	"testing"
)

// Known GBK byte sequences (generated with Python: temp/gbkbytes.py). The UTF-8
// side is the expected decode result.
var (
	gbkShiBai     = []byte{0xCA, 0xA7, 0xB0, 0xDC} // "失败"
	gbkXinTiao    = []byte{0xD0, 0xC4, 0xCC, 0xF8} // "心跳"
	gbkZhengChang = []byte{0xD5, 0xFD, 0xB3, 0xA3} // "正常"
)

func TestDecodeANSIKnownBytes(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("ANSI decoding uses the Windows ANSI code page")
	}
	cases := []struct {
		in   []byte
		want string
	}{
		{gbkShiBai, "失败"},
		{gbkXinTiao, "心跳"},
		{gbkZhengChang, "正常"},
		{[]byte("plain ascii"), "plain ascii"},
		{[]byte(""), ""},
		{[]byte("dev=7 \xD0\xC4\xCC\xF8 ok"), "dev=7 心跳 ok"},
	}
	for _, c := range cases {
		got, ok := decodeANSI(c.in)
		if !ok || got != c.want {
			t.Errorf("decodeANSI(% X) = %q, %v; want %q, true", c.in, got, ok, c.want)
		}
	}
	// Strict mode: genuinely invalid bytes must report failure instead of being
	// silently substituted with '?' or U+FFFD.
	for _, bad := range [][]byte{{0xFF}, {0x81, 0x20}, {0x81}} {
		if got, ok := decodeANSI(bad); ok {
			t.Errorf("decodeANSI(% X) = %q, true; want failure", bad, got)
		}
	}
}

func TestLooksBinaryAndUTF16BOM(t *testing.T) {
	if looksBinary([]byte("plain text\n")) {
		t.Error("plain text must not look binary")
	}
	if !looksBinary([]byte("a\x00b")) {
		t.Error("a NUL byte means binary")
	}
	if !looksBinary([]byte{0xD0, 0x00, 0xC4}) {
		t.Error("NUL among GBK bytes still means binary")
	}
	if !hasUTF16BOM([]byte{0xFF, 0xFE, 0x41, 0x00}) {
		t.Error("FF FE is a UTF-16LE BOM")
	}
	if !hasUTF16BOM([]byte{0xFE, 0xFF, 0x00, 0x41}) {
		t.Error("FE FF is a UTF-16BE BOM")
	}
	if hasUTF16BOM([]byte("plain")) || hasUTF16BOM(nil) {
		t.Error("plain text has no UTF-16 BOM")
	}
}

func TestClipRange(t *testing.T) {
	const mb = 1 << 20
	cases := []struct {
		size, from, length, maxLen int64
		start, n                   int64
		truncated                  bool
	}{
		{100, 0, 0, mb, 0, 100, false},   // to the end
		{100, 10, 20, mb, 10, 20, false}, // exact window
		{100, 90, 20, mb, 90, 10, true},  // clipped by EOF
		{100, 100, 5, mb, 100, 0, true},  // from == size
		{100, 200, 5, mb, 200, 0, true},  // from past EOF
		{100, -5, 10, mb, 0, 10, false},  // negative from clamps to 0
		{100, 0, 0, 30, 0, 30, true},     // clipped by maxLen
		{100, 10, -1, mb, 10, 90, false}, // negative length means to the end
		{0, 0, 10, mb, 0, 0, true},       // empty file: the request cannot be met
	}
	for _, c := range cases {
		start, n, tr := clipRange(c.size, c.from, c.length, c.maxLen)
		if start != c.start || n != c.n || tr != c.truncated {
			t.Errorf("clipRange(%d,%d,%d,%d) = (%d,%d,%v), want (%d,%d,%v)",
				c.size, c.from, c.length, c.maxLen, start, n, tr, c.start, c.n, c.truncated)
		}
	}
}

// TestBytesDisplay pins the /fs/bytes rendering rules, including the case that
// used to read the whole file: a window that cuts a character in half.
func TestBytesDisplay(t *testing.T) {
	if got, enc := bytesDisplay([]byte("hello 心跳\n"), 0, false); got != "hello 心跳\n" || enc != "utf-8" {
		t.Errorf("utf-8 pass-through: got %q enc=%q", got, enc)
	}
	if got, enc := bytesDisplay(nil, 5, false); got != "" || enc != "utf-8" {
		t.Errorf("empty range: got %q enc=%q", got, enc)
	}
	if got, _ := bytesDisplay([]byte{0x41}, 0x10, true); !strings.Contains(got, "00000010") {
		t.Errorf("explicit --hex must dump: %q", got)
	}

	skipUnlessWindows(t)
	if got, enc := bytesDisplay(gbkXinTiao, 0, false); got != "心跳" || enc != "ansi" {
		t.Errorf("complete GBK bytes: got %q enc=%q", got, enc)
	}
	// 0x0A + the first three bytes of "心跳": not UTF-8, not complete ANSI.
	half := []byte{0x0A, 0xD0, 0xC4, 0xCC}
	got, enc := bytesDisplay(half, 7, false)
	if enc != "binary" || !strings.Contains(got, "00000007") {
		t.Errorf("half-character window must fall back to a dump: enc=%q content=%q", enc, got)
	}
}

func TestHexDump(t *testing.T) {
	data := []byte{0x7f, 'E', 'L', 'F', 0x02, 0x00, 0x41}
	got := hexDump(data, 0x10)
	for _, want := range []string{"00000010", "7f 45 4c 46 02 00 41", "|.ELF..A|"} {
		if !strings.Contains(got, want) {
			t.Errorf("hexDump missing %q in:\n%s", want, got)
		}
	}
	if !strings.HasSuffix(got, "\n") {
		t.Error("hexDump must end with a newline")
	}
	// Full 16-byte row: all bytes rendered, no filler blanks inside the ASCII column.
	row := hexDump([]byte("0123456789abcdef"), 0)
	if !strings.Contains(row, "|0123456789abcdef|") {
		t.Errorf("hexDump ASCII column wrong:\n%s", row)
	}
	// Offset must be offset by base.
	if !strings.HasPrefix(hexDump([]byte{0x41}, 0x100), "00000100") {
		t.Errorf("hexDump base offset ignored:\n%s", hexDump([]byte{0x41}, 0x100))
	}
}
