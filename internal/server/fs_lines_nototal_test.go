package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"remote/internal/proto"
)

// countingReaderAt reports how many bytes a --no-total read actually pulled,
// which is the whole point of the mode.
type countingReaderAt struct {
	r    *bytes.Reader
	read int64
}

func (c *countingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	atomic.AddInt64(&c.read, int64(n))
	return n, err
}

var noTotalContents = []struct{ name, body string }{
	{"plain utf8", "alpha\nbeta\ngamma\n"},
	{"no trailing newline", "alpha\nbeta"},
	{"crlf", "alpha\r\nbeta\r\ngamma\r\n"},
	{"crlf no trailing newline", "alpha\r\nbeta\r\ngamma"},
	{"blank lines", "a\n\n\nb\n"},
	{"single line", "solo"},
	{"empty", ""},
	{"only newlines", "\n\n\n"},
	{"one newline", "\n"},
	{"trailing blank line", "a\n\n"},
	{"utf8 bom", "\xEF\xBB\xBFalpha\nbeta\n"},
	{"utf8 bom only", "\xEF\xBB\xBF"},
	{"multibyte utf8", "中文行一\n中文行二\nASCII\n末行没有换行"},
	{"long line", strings.Repeat("长x", 3000) + "\ntail\n"},
	{"many lines", strings.Repeat("0123456789 行\n", 40)},
}

var noTotalRequests = []proto.LinesRequest{
	{Mode: proto.LinesHead},
	{Mode: proto.LinesHead, N: 1},
	{Mode: proto.LinesHead, N: 3},
	{Mode: proto.LinesHead, N: 99},
	{Mode: proto.LinesTail},
	{Mode: proto.LinesTail, N: 1},
	{Mode: proto.LinesTail, N: 2},
	{Mode: proto.LinesTail, N: 99},
	{Mode: proto.LinesRange, From: 1, To: 1},
	{Mode: proto.LinesRange, From: 2, To: 3},
	{Mode: proto.LinesRange, From: 2},
	{Mode: proto.LinesRange, From: 9, To: 12},
	{Mode: proto.LinesRange, From: 3, To: 2},
	{Mode: proto.LinesRange, From: 40, To: 45},
}

// Every value the fast path reports must equal the whole-file path's; the only
// freedom it has is to say "unknown" (-1) for the line numbers and total it did
// not read far enough to know. Tiny chunks put multi-byte characters, CRLF
// pairs and the BOM across chunk boundaries.
func TestLinesNoTotalMatchesWholeFilePath(t *testing.T) {
	defer func(old int) { linesNoTotalChunk = old }(linesNoTotalChunk)
	path := filepath.Join(t.TempDir(), "body.txt")
	for _, chunk := range []int{1, 2, 3, 7, 64, 64 << 10} {
		linesNoTotalChunk = chunk
		for _, c := range noTotalContents {
			if err := os.WriteFile(path, []byte(c.body), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, req := range noTotalRequests {
				want := refLinesView(t, path, req)
				got, ok, err := linesNoTotal(bytes.NewReader([]byte(c.body)), int64(len(c.body)), req, linesCap)
				if err != nil || !ok {
					t.Fatalf("chunk=%d %s %+v: ok=%v err=%v", chunk, c.name, req, ok, err)
				}
				tag := c.name + " " + strconv.Itoa(chunk)
				if got.Content != want.Content || got.Encoding != want.Encoding {
					t.Fatalf("%s %+v: content %q (%s), want %q (%s)", tag, req, got.Content, got.Encoding, want.Content, want.Encoding)
				}
				for _, f := range []struct {
					name      string
					got, want int
				}{{"From", got.From, want.From}, {"To", got.To, want.To}, {"Total", got.Total, want.Total}} {
					if f.got != f.want && f.got != proto.LinesUnknown {
						t.Fatalf("%s %+v: %s = %d, want %d or unknown", tag, req, f.name, f.got, f.want)
					}
				}
				// Only a tail that stopped before the start of the file may leave
				// its line numbers unknown; head and range always count from 1.
				if req.Mode != proto.LinesTail && (got.From == proto.LinesUnknown || got.To == proto.LinesUnknown) {
					t.Fatalf("%s %+v: %s left its line numbers unknown", tag, req, req.Mode)
				}
			}
		}
	}
}

// Head and range stop reading once the last requested line is complete, and
// tail reads back from the end: none of them may read the whole file.
func TestLinesNoTotalReadsOnlyAroundTheWindow(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 200000; i++ {
		sb.WriteString("2026-09-14 19:30:00 INFO device=19999 seq=")
		sb.WriteString(strconv.Itoa(i))
		sb.WriteString("\n")
	}
	data := []byte(sb.String())
	for _, req := range []proto.LinesRequest{
		{Mode: proto.LinesHead, N: 10},
		{Mode: proto.LinesTail, N: 10},
		{Mode: proto.LinesRange, From: 1000, To: 1010},
	} {
		r := &countingReaderAt{r: bytes.NewReader(data)}
		got, ok, err := linesNoTotal(r, int64(len(data)), req, linesCap)
		if err != nil || !ok {
			t.Fatalf("%+v: ok=%v err=%v", req, ok, err)
		}
		if got.Content == "" {
			t.Fatalf("%+v: empty content", req)
		}
		if limit := int64(4 * linesNoTotalChunk); r.read > limit {
			t.Errorf("%+v read %d of %d bytes, want at most %d", req, r.read, len(data), limit)
		}
	}
}

// Text the fast path cannot read as UTF-8 is never returned from it: it reports
// not-ok so the caller falls back to the whole-file decoder (or refuses a file
// too large for it), instead of handing out UTF-16 with NULs or GBK as mojibake.
func TestLinesNoTotalRejectsNonUTF8(t *testing.T) {
	for _, c := range []struct {
		name string
		body []byte
	}{
		{"utf16le bom", []byte("\xff\xfea\x00\n\x00b\x00\n\x00")},
		{"utf16be bom", []byte("\xfe\xff\x00a\x00\n\x00b\x00\n")},
		{"gbk", joinBytes(gbkShiBai, []byte("\n"), gbkXinTiao, []byte("\n"))},
		{"nul bytes", []byte("a\x00b\nc\n")},
	} {
		for _, req := range []proto.LinesRequest{{Mode: proto.LinesHead}, {Mode: proto.LinesTail}, {Mode: proto.LinesRange, From: 1, To: 2}} {
			_, ok, err := linesNoTotal(bytes.NewReader(c.body), int64(len(c.body)), req, linesCap)
			if err != nil || ok {
				t.Errorf("%s %+v: ok=%v err=%v, want not ok and no error", c.name, req, ok, err)
			}
		}
	}
}

// The response is still bounded: a window larger than the cap is an error, not
// a multi-gigabyte JSON body.
func TestLinesNoTotalCapsTheWindow(t *testing.T) {
	data := []byte(strings.Repeat("0123456789\n", 1000))
	for _, req := range []proto.LinesRequest{
		{Mode: proto.LinesHead, N: 900},
		{Mode: proto.LinesTail, N: 900},
		{Mode: proto.LinesRange, From: 2},
	} {
		_, _, err := linesNoTotal(bytes.NewReader(data), int64(len(data)), req, 4096)
		if !errors.Is(err, errLinesWindowTooLarge) {
			t.Errorf("%+v: err = %v, want errLinesWindowTooLarge", req, err)
		}
	}
}

func postLines(t *testing.T, s *Server, req proto.LinesRequest) (*httptest.ResponseRecorder, proto.LinesResponse) {
	t.Helper()
	body, _ := json.Marshal(req)
	rec := httptest.NewRecorder()
	s.fsLines(rec, httptest.NewRequest(http.MethodPost, "/fs/lines", bytes.NewReader(body)), body)
	var resp proto.LinesResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
	}
	return rec, resp
}

// Through the handler: a log over the whole-file cap is refused by default and
// served with --no-total; a small GBK file under --no-total falls back to the
// whole-file path and comes back decoded, with its total.
func TestFsLinesNoTotalHandler(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	dir := t.TempDir()

	big := filepath.Join(dir, "big.log")
	var sb strings.Builder
	for i := 0; sb.Len() <= linesCap; i++ {
		sb.WriteString("2026-09-14 19:30:00 INFO device=19999 seq=")
		sb.WriteString(strconv.Itoa(i))
		sb.WriteString("\r\n")
	}
	sb.WriteString("最后一行")
	if err := os.WriteFile(big, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if rec, _ := postLines(t, f.srv, proto.LinesRequest{Path: big, Mode: proto.LinesTail, N: 2}); rec.Code == http.StatusOK {
		t.Fatal("a file over the cap was served without --no-total")
	}
	rec, got := postLines(t, f.srv, proto.LinesRequest{Path: big, Mode: proto.LinesTail, N: 2, NoTotal: true})
	if rec.Code != http.StatusOK {
		t.Fatalf("--no-total tail: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.HasSuffix(got.Content, "\n最后一行") || strings.Contains(got.Content, "\r") || got.Total != proto.LinesUnknown {
		t.Errorf("--no-total tail = %+v", got)
	}

	gbk := filepath.Join(dir, "gbk.log")
	if err := os.WriteFile(gbk, joinBytes(gbkShiBai, []byte("\r\n"), gbkXinTiao, []byte("\r\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	rec, got = postLines(t, f.srv, proto.LinesRequest{Path: gbk, Mode: proto.LinesTail, N: 1, NoTotal: true})
	want := refLinesView(t, gbk, proto.LinesRequest{Mode: proto.LinesTail, N: 1})
	want.Path = gbk
	if rec.Code != http.StatusOK || got != want {
		t.Errorf("GBK under --no-total: %d %+v, want the whole-file result %+v", rec.Code, got, want)
	}

	bigUTF16 := filepath.Join(dir, "big16.log")
	if err := os.WriteFile(bigUTF16, append([]byte("\xff\xfe"), bytes.Repeat([]byte("a\x00\n\x00"), linesCap/4+1)...), 0o644); err != nil {
		t.Fatal(err)
	}
	if rec, _ := postLines(t, f.srv, proto.LinesRequest{Path: bigUTF16, Mode: proto.LinesHead, NoTotal: true}); rec.Code == http.StatusOK {
		t.Error("a UTF-16 file over the cap was served by the UTF-8 fast path")
	} else if !strings.Contains(rec.Body.String(), "UTF-8") {
		t.Errorf("refusal should say the fast path reads UTF-8 only: %s", rec.Body.String())
	}
}

// --no-total against the existing sliced path on the same 12 MB log.
func benchLinesNoTotal(b *testing.B, req proto.LinesRequest) {
	var sb strings.Builder
	for i := 0; i < 200000; i++ {
		sb.WriteString("2026-09-12 11:00:00 INFO device=19999 state=online seq=")
		sb.WriteString(strconv.Itoa(i))
		sb.WriteString("\n")
	}
	path := filepath.Join(b.TempDir(), "big.log")
	if err := os.WriteFile(path, []byte(sb.String()), 0o644); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(sb.Len()))
	b.ReportAllocs()
	for b.Loop() {
		f, err := os.Open(path)
		if err != nil {
			b.Fatal(err)
		}
		fi, _ := f.Stat()
		if _, ok, err := linesNoTotal(f, fi.Size(), req, linesCap); err != nil || !ok {
			b.Fatal(ok, err)
		}
		f.Close()
	}
}

func BenchmarkLinesTailNoTotal(b *testing.B) {
	benchLinesNoTotal(b, proto.LinesRequest{Mode: proto.LinesTail, N: 10})
}
func BenchmarkLinesHeadNoTotal(b *testing.B) {
	benchLinesNoTotal(b, proto.LinesRequest{Mode: proto.LinesHead, N: 10})
}
