package server

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cat reads at most catCap bytes, but a non-UTF-8 file used to be handed to
// PowerShell *by path*, which read the whole thing again — the prefix limit
// bounded the response, not the work. decodeText now takes only the bytes that
// were already read, so re-reading is not expressible.
func TestDecodeTextDecodesTheGivenBytesOnly(t *testing.T) {
	// No file is involved at all: if decoding still needed a path, this could
	// not compile, let alone pass.
	txt, enc := decodeText(gbkShiBai)
	if enc != "ansi" && enc != "binary?" {
		t.Fatalf("unexpected encoding %q", enc)
	}
	if enc == "ansi" && txt != "失败" {
		t.Errorf("got %q, want 失败", txt)
	}
}

// The UTF-8 path returns the bytes as they are, so the ANSI path must not trim
// the tail either — it used to TrimRight "\r\n", quietly changing the file's
// last line depending only on its encoding.
func TestDecodeTextKeepsTrailingNewlines(t *testing.T) {
	utf8Text, _ := decodeText([]byte("hello\r\n\r\n"))
	if utf8Text != "hello\r\n\r\n" {
		t.Errorf("utf-8 tail changed: %q", utf8Text)
	}

	ansi := append(append([]byte{}, gbkShiBai...), '\r', '\n', '\r', '\n')
	ansiText, enc := decodeText(ansi)
	if !strings.HasSuffix(ansiText, "\r\n\r\n") {
		t.Errorf("%s tail was trimmed: %q", enc, ansiText)
	}
}

// The prefix cap must bound what is read, not just what is returned.
func TestCatPrefixBoundsTheReadOfANonUTF8File(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "big.log")

	// catCap of GBK text, then a marker that must never appear in the answer.
	chunk := bytes.Repeat(gbkZhengChang, 1024)
	var buf bytes.Buffer
	for buf.Len() < catCap {
		buf.Write(chunk)
	}
	buf.WriteString("MARKER_PAST_THE_PREFIX")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	raw, truncated, err := readFilePrefix(p, catCap)
	if err != nil {
		t.Fatal(err)
	}
	if !truncated {
		t.Fatal("a file past the cap must report truncated")
	}
	if len(raw) > catCap {
		t.Errorf("read %d bytes, cap is %d", len(raw), catCap)
	}
	txt, _ := decodeText(raw)
	if strings.Contains(txt, "MARKER_PAST_THE_PREFIX") {
		t.Error("decoding reached past the prefix")
	}
}

// The existing encoding contract must not drift while the ANSI branch changes.
func TestDecodeTextEncodingLabels(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
		want string
	}{
		{"utf-8 bom", append([]byte{0xEF, 0xBB, 0xBF}, []byte("hi")...), "utf-8-bom"},
		{"utf-16le", append([]byte{0xFF, 0xFE}, 'h', 0, 'i', 0), "utf-16le"},
		{"utf-16be", append([]byte{0xFE, 0xFF}, 0, 'h', 0, 'i'), "utf-16be"},
		{"plain utf-8", []byte("plain"), "utf-8"},
	}
	for _, c := range cases {
		if _, enc := decodeText(c.in); enc != c.want {
			t.Errorf("%s: got %q, want %q", c.name, enc, c.want)
		}
	}
}
