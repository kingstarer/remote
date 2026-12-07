package server

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"remote/internal/proto"
)

// refLinesView is the body fsLines used to run: decode the whole file, split
// every line, then slice the window out of that. It stays here because the
// sliced path must return the same content, the same line numbers, the same
// total and the same encoding label.
func refLinesView(t testing.TB, path string, req proto.LinesRequest) proto.LinesResponse {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text, enc := decodeText(raw)
	lines := splitFileLines(text)
	from, to := sliceLineRange(req, len(lines))
	content := ""
	if from > 0 {
		content = strings.Join(lines[from-1:to], "\n")
	}
	return proto.LinesResponse{Path: path, Content: content, From: from, To: to, Total: len(lines), Encoding: enc}
}

func TestLinesViewMatchesWholeFilePath(t *testing.T) {
	contents := []struct{ name, body string }{
		{"plain utf8", "alpha\nbeta\ngamma\n"},
		{"no trailing newline", "alpha\nbeta"},
		{"crlf", "alpha\r\nbeta\r\ngamma\r\n"},
		{"blank lines", "a\n\n\nb\n"},
		{"single line", "solo"},
		{"empty", ""},
		{"only newlines", "\n\n\n"},
		{"trailing blank line", "a\n\n"},
		{"utf8 bom", "\xEF\xBB\xBFalpha\nbeta\n"},
		{"utf16le bom", "\xff\xfea\x00l\x00p\x00h\x00a\x00\n\x00b\x00"},
		{"multibyte utf8", "中文行一\n中文行二\nASCII\n"},
		{"long line", strings.Repeat("x", 5000) + "\ntail\n"},
	}
	requests := []proto.LinesRequest{
		{Mode: proto.LinesHead},
		{Mode: proto.LinesHead, N: 1},
		{Mode: proto.LinesHead, N: 99},
		{Mode: proto.LinesTail},
		{Mode: proto.LinesTail, N: 2},
		{Mode: proto.LinesTail, N: 99},
		{Mode: proto.LinesRange, From: 1, To: 1},
		{Mode: proto.LinesRange, From: 2, To: 3},
		{Mode: proto.LinesRange, From: 2},
		{Mode: proto.LinesRange, From: 9, To: 12},
		{Mode: proto.LinesRange, From: 3, To: 2},
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "body.txt")
	s := &Server{}
	for _, c := range contents {
		if err := os.WriteFile(path, []byte(c.body), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, req := range requests {
			want := refLinesView(t, path, req)
			got, err := s.linesView(path, req)
			if err != nil {
				t.Fatalf("%s %+v: %v", c.name, req, err)
			}
			if got != want {
				t.Errorf("%s %+v:\n got %+v\nwant %+v", c.name, req, got, want)
			}
		}
	}
}

// A window taken from the tail is the case that has to count every line to know
// where it starts, so it is worth asserting the numbers directly rather than
// only against the other implementation.
func TestLinesViewTailOfLargeFile(t *testing.T) {
	var sb strings.Builder
	const total = 5000
	for i := 0; i < total; i++ {
		sb.WriteString("line ")
		sb.WriteString(strconv.Itoa(i))
		sb.WriteString("\n")
	}
	path := filepath.Join(t.TempDir(), "big.log")
	if err := os.WriteFile(path, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := (&Server{}).linesView(path, proto.LinesRequest{Mode: proto.LinesTail, N: 3})
	if err != nil {
		t.Fatal(err)
	}
	if got.Total != total {
		t.Errorf("Total = %d, want %d", got.Total, total)
	}
	if got.From != total-2 || got.To != total {
		t.Errorf("window = %d..%d, want %d..%d", got.From, got.To, total-2, total)
	}
	if want := "line 4997\nline 4998\nline 4999"; got.Content != want {
		t.Errorf("Content = %q, want %q", got.Content, want)
	}
}

func TestLinesViewMissingFile(t *testing.T) {
	_, err := (&Server{}).linesView(filepath.Join(t.TempDir(), "absent.log"), proto.LinesRequest{Mode: proto.LinesHead})
	if err == nil {
		t.Fatal("missing file must return an error so the handler can report it")
	}
}

// The saving is in what never gets materialised: the whole-file path builds one
// string for the file plus one per line, where the sliced path touches only the
// requested window. Run with -benchmem to see it.
func benchLinesTail(b *testing.B, sliced bool) {
	var sb strings.Builder
	const lines = 200000
	for i := 0; i < lines; i++ {
		sb.WriteString("2026-09-12 11:00:00 INFO device=19999 state=online seq=")
		sb.WriteString(strconv.Itoa(i))
		sb.WriteString("\n")
	}
	path := filepath.Join(b.TempDir(), "big.log")
	if err := os.WriteFile(path, []byte(sb.String()), 0o644); err != nil {
		b.Fatal(err)
	}
	req := proto.LinesRequest{Mode: proto.LinesTail, N: 10}
	s := &Server{}
	b.SetBytes(int64(sb.Len()))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if sliced {
			if _, err := s.linesView(path, req); err != nil {
				b.Fatal(err)
			}
			continue
		}
		refLinesView(b, path, req)
	}
}

func BenchmarkLinesTailWholeFile(b *testing.B) { benchLinesTail(b, false) }
func BenchmarkLinesTailSliced(b *testing.B)    { benchLinesTail(b, true) }
