package server

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"remote/internal/proto"
)

// refGrep pins the semantics of the pre-optimization implementation (whole file
// to string, strings.Split, per-line regexp). It is the equivalence oracle: the
// new matcher/grepData path must produce exactly these results.
func refGrep(data []byte, pattern string, ignoreCase bool, max int) ([]matchedLine, bool) {
	flags := ""
	if ignoreCase {
		flags = "(?i)"
	}
	re := regexp.MustCompile(flags + pattern)
	if max <= 0 {
		max = grepMaxHits
	}
	var out []matchedLine
	for i, line := range strings.Split(string(data), "\n") {
		if re.MatchString(line) {
			out = append(out, matchedLine{No: i + 1, Text: strings.TrimRight(line, "\r")})
			if len(out) >= max {
				return out, true
			}
		}
	}
	return out, false
}

func testMatcher(t *testing.T, pattern string, ignoreCase bool) *lineMatcher {
	t.Helper()
	m, err := newLineMatcher(pattern, ignoreCase)
	if err != nil {
		t.Fatalf("newLineMatcher(%q, ic=%v): %v", pattern, ignoreCase, err)
	}
	return m
}

// chunkReader hands out at most n bytes per Read so tests can drive the exact
// chunk boundaries of the streaming path (1-byte chunks, keywords split across
// chunks, UTF-8 runes split across chunks, ...).
type chunkReader struct {
	data []byte
	n    int
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := r.n
	if n > len(p) {
		n = len(p)
	}
	if n > len(r.data) {
		n = len(r.data)
	}
	copy(p, r.data[:n])
	r.data = r.data[n:]
	return n, nil
}

// runNew exercises the streaming path end to end at a given chunk size.
func runNew(t *testing.T, data []byte, pattern string, ignoreCase bool, max, chunk int) ([]matchedLine, bool) {
	t.Helper()
	m := testMatcher(t, pattern, ignoreCase)
	hits, truncated, err := grepStream(&chunkReader{data: data, n: chunk}, m, max)
	if err != nil {
		t.Fatalf("grepStream(%q, chunk=%d): %v", pattern, chunk, err)
	}
	return hits, truncated
}

// TestGrepEquivalenceWithLegacy is the safety net for the fast path: for every
// pattern/text/max combination the optimized matcher must reproduce the old
// implementation byte for byte (line numbers, trimmed text, truncation flag).
func TestGrepEquivalenceWithLegacy(t *testing.T) {
	texts := map[string]string{
		"empty":             "",
		"only newline":      "\n",
		"two hits":          "ERROR one\nERROR two\n",
		"no newline at eof": "tail ERROR",
		"crlf":              "ERROR crlf\r\nother\r\n",
		"stray cr":          "ERROR x\ry\n",
		"blank lines":       "\n\n\n",
		"mixed":             "alpha\nERROR mid\n\nERROR tail\n",
		"utf8 chinese":      "心跳 正常\nERROR 中文\n",
		"absent":            "nothing to see here\n",
		"long":              strings.Repeat("noise\n", 50) + "ERROR last\n",
		"trailing blanks":   "ERROR a\n\n\n",
	}
	patterns := []string{
		"ERROR", "error", "deviceId=49999", "心跳", `a\.b`, "err.*failed",
		"ERROR$", "^ERROR", `\d+`, "ERROR|other", "e?rror", ".*", "ERROR.*tail",
		// multi-literal alternations (the fast path added for AI multi-keyword
		// searches) plus the shapes that must NOT be downgraded
		"ERROR|WARN", "心跳|失败|超时", "deviceId|心跳", "ERROR|error",
		"a|b|c", "a|", "ab|a", "A$|B", `\d+|ERROR`,
	}
	for tname, text := range texts {
		for _, pat := range patterns {
			for _, ic := range []bool{false, true} {
				for _, max := range []int{0, 2} {
					for _, chunk := range []int{1, 2, 3, 7, 64} {
						name := fmt.Sprintf("%s/pat=%s/ic=%v/max=%d/chunk=%d", tname, pat, ic, max, chunk)
						t.Run(name, func(t *testing.T) {
							data := []byte(text)
							want, wantTrunc := refGrep(data, pat, ic, max)
							got, gotTrunc := runNew(t, data, pat, ic, max, chunk)
							if !reflect.DeepEqual(got, want) || gotTrunc != wantTrunc {
								t.Fatalf("mismatch\n got=%#v trunc=%v\nwant=%#v trunc=%v",
									got, gotTrunc, want, wantTrunc)
							}
						})
					}
				}
			}
		}
	}
}

// TestLineMatcherStrategy checks which strategy a pattern selects: the literal
// fast path, the prefilter-only regexp path, or plain regexp.
func TestLineMatcherStrategy(t *testing.T) {
	cases := []struct {
		pattern    string
		ignoreCase bool
		literals   []string // expected fast-path literals; nil => regexp path
		prefix     string   // expected whole-file prefilter; "" => none
	}{
		// Fast-path entries carry no separate prefix: checking every literal
		// already serves as the whole-file prefilter.
		{"ERROR", false, []string{"ERROR"}, ""},
		{"deviceId=49999", false, []string{"deviceId=49999"}, ""},
		{"心跳", false, []string{"心跳"}, ""},
		{`a\.b`, false, []string{"a.b"}, ""}, // escaped dot is still a literal
		// Pure literal alternations take the same fast path: a line matches
		// "A|B|C" exactly when it contains any of the literals.
		{"ERROR|WARN", false, []string{"ERROR", "WARN"}, ""},
		{"心跳|失败|超时", false, []string{"心跳", "失败", "超时"}, ""},
		{"deviceId|心跳", false, []string{"deviceId", "心跳"}, ""},
		{"ERROR|error", false, []string{"ERROR", "error"}, ""},
		// Everything below must stay on the regexp path.
		{"err.*failed", false, nil, "err"},
		{"ERROR$", false, nil, "ERROR"},
		{"ERROR.*tail", false, nil, "ERROR"},
		{`\d+`, false, nil, ""},
		// Anchored patterns still expose a prefix: any match contains "ERROR",
		// so prefiltering files that lack it stays sound.
		{"^ERROR", false, nil, "ERROR"},
		{"^A|B", false, nil, ""},      // anchored branch: not a plain literal OR
		{`\d+|ERROR`, false, nil, ""}, // non-literal branch
		{"a|", false, nil, ""},        // empty branch matches everything
		{"a|b|c", false, nil, ""},     // simplified to a character class
		{"ab|a", false, nil, "a"},     // simplified to a prefix concat; "a" is a sound prefilter
		{"(?i)error", false, nil, ""}, // inline folding: the literal is uppercased
		{"(?i)error|warn", false, nil, ""},
		{"error", true, nil, ""}, // -i uses Unicode folding; must not downgrade
	}
	for _, c := range cases {
		m := testMatcher(t, c.pattern, c.ignoreCase)
		gotPrefix := ""
		if m.prefix != nil {
			gotPrefix = string(m.prefix)
		}
		var gotLiterals []string
		for _, l := range m.literals {
			gotLiterals = append(gotLiterals, string(l))
		}
		if !reflect.DeepEqual(gotLiterals, c.literals) || gotPrefix != c.prefix {
			t.Errorf("%q(ic=%v): literals=%q prefix=%q, want literals=%q prefix=%q",
				c.pattern, c.ignoreCase, gotLiterals, gotPrefix, c.literals, c.prefix)
		}
	}
}

func TestLineMatcherBadPattern(t *testing.T) {
	if _, err := newLineMatcher("(", false); err == nil {
		t.Fatal(`newLineMatcher("(") should fail to compile`)
	}
	if _, err := newLineMatcher("a{3,2}", false); err == nil {
		t.Fatal("invalid repetition should fail to compile")
	}
}

func TestMayContainPrefilter(t *testing.T) {
	m := testMatcher(t, "ERROR", false)
	if m.mayContain([]byte("no match here\n")) {
		t.Error("mayContain must be false when the literal is absent")
	}
	if !m.mayContain([]byte("has ERROR inside\n")) {
		t.Error("mayContain must be true when the literal is present")
	}
	// A pattern without a literal prefix must never prefilter: skipping the file
	// would be unsound.
	m2 := testMatcher(t, `\d+`, false)
	if !m2.mayContain([]byte("nothing at all")) {
		t.Error("patterns without a literal prefix must not prefilter")
	}
	// Prefix-only patterns are sound to prefilter with.
	m3 := testMatcher(t, "err.*failed", false)
	if m3.mayContain([]byte("nothing at all")) {
		t.Error("prefix prefilter should reject a file lacking the prefix")
	}
	// Multi-literal alternations prefilter per literal.
	m4 := testMatcher(t, "ERROR|WARN", false)
	if m4.mayContain([]byte("nothing here\n")) {
		t.Error("multi-literal prefilter should reject a file lacking every literal")
	}
	if !m4.mayContain([]byte("has WARN inside\n")) {
		t.Error("multi-literal prefilter should accept a file containing one literal")
	}
}

func TestGrepStreamTruncation(t *testing.T) {
	data := []byte("ERROR 1\nERROR 2\nERROR 3\n")
	m := testMatcher(t, "ERROR", false)

	hits, trunc, err := grepStream(bytes.NewReader(data), m, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 || !trunc {
		t.Fatalf("max=2: got %d hits trunc=%v, want 2 hits trunc=true", len(hits), trunc)
	}
	if hits[0].No != 1 || hits[1].No != 2 || hits[0].Text != "ERROR 1" {
		t.Fatalf("unexpected hits: %#v", hits)
	}

	hits, trunc, err = grepStream(bytes.NewReader(data), m, 0) // 0 => default cap
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 3 || trunc {
		t.Fatalf("max=0: got %d hits trunc=%v, want 3 hits trunc=false", len(hits), trunc)
	}

	hits, trunc, err = grepStream(bytes.NewReader(data), m, 3) // exactly the number of matches
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 3 || !trunc {
		t.Fatalf("max=3: got %d hits trunc=%v, want 3 hits trunc=true (legacy reports truncated at the cap)", len(hits), trunc)
	}
}

// TestGrepStreamChunkBoundaries sweeps every chunk size over Chinese text and a
// multi-literal pattern, so cross-chunk lines, cross-chunk keywords and
// cross-chunk UTF-8 runes are all exercised.
func TestGrepStreamChunkBoundaries(t *testing.T) {
	data := []byte("第一行 心跳 正常\n第二行 失败 超时\n第三行 deviceId=7\n第四行\n")
	pattern := "心跳|失败|超时"
	m := testMatcher(t, pattern, false)
	want, wantTrunc := refGrep(data, pattern, false, 0)
	for chunk := 1; chunk <= len(data)+2; chunk++ {
		got, trunc, err := grepStream(&chunkReader{data: data, n: chunk}, m, 0)
		if err != nil {
			t.Fatalf("chunk=%d: %v", chunk, err)
		}
		if !reflect.DeepEqual(got, want) || trunc != wantTrunc {
			t.Errorf("chunk=%d: got %#v trunc=%v, want %#v trunc=%v", chunk, got, trunc, want, wantTrunc)
		}
	}
}

// TestGrepStreamNonUTF8IsDecoded: non-UTF-8 bytes are no longer a reason to skip
// a file — they are decoded line by line. (The old "reject the whole file" rule
// now applies only with --no-gbk, covered by TestGrepStreamNoGBK.)
func TestGrepStreamNonUTF8IsDecoded(t *testing.T) {
	skipUnlessWindows(t)
	m := testMatcher(t, "失败", false)
	data := append(append([]byte{}, gbkShiBai...), '\n') // "失败" in GBK
	for _, chunk := range []int{1, 2, 64} {
		hits, _, err := grepStream(&chunkReader{data: data, n: chunk}, m, 0)
		if err != nil {
			t.Fatalf("chunk=%d: GBK input must be decoded, not rejected: %v", chunk, err)
		}
		if len(hits) != 1 || hits[0].Text != "失败" || hits[0].Encoding != "gbk" {
			t.Fatalf("chunk=%d: unexpected hits: %#v", chunk, hits)
		}
	}
}

// TestGrepStreamAcceptsUTF8AcrossChunks is the counterpart: a valid multi-byte
// rune split across two chunks must NOT be mistaken for invalid UTF-8.
func TestGrepStreamAcceptsUTF8AcrossChunks(t *testing.T) {
	m := testMatcher(t, "心跳", false)
	data := []byte("心跳正常\n中文行\n")
	for chunk := 1; chunk <= len(data); chunk++ {
		hits, _, err := grepStream(&chunkReader{data: data, n: chunk}, m, 0)
		if err != nil {
			t.Fatalf("chunk=%d: valid UTF-8 rejected: %v", chunk, err)
		}
		if len(hits) != 1 || hits[0].No != 1 {
			t.Fatalf("chunk=%d: got %#v, want one hit on line 1", chunk, hits)
		}
	}
}

// TestGrepStreamStopsReadingAtCap proves the win over whole-file reads: once
// the cap is reached the rest of the stream is never read.
func TestGrepStreamStopsReadingAtCap(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 50; i++ {
		sb.WriteString("ERROR hit\n")
	}
	sb.WriteString(strings.Repeat("tail line\n", 200))
	r := &chunkReader{data: []byte(sb.String()), n: 8}
	m := testMatcher(t, "ERROR", false)
	hits, trunc, err := grepStream(r, m, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 3 || !trunc {
		t.Fatalf("got %d hits trunc=%v, want 3 hits trunc=true", len(hits), trunc)
	}
	if len(r.data) == 0 {
		t.Error("stream was drained: reading must stop once the cap is reached")
	}
}

// TestGrepStreamSplitSemantics pins the line-splitting rules against
// strings.Split, including the trailing empty line a final newline produces and
// the last partial line when there is none. ".*" matches every line, so the
// hits are exactly the split result.
func TestGrepStreamSplitSemantics(t *testing.T) {
	cases := []string{
		"", "a", "a\n", "a\nb", "a\nb\n", "\n", "\n\n", "a\r\nb\r\n", "a\r\r\n", "中文\n心跳\n",
	}
	m := testMatcher(t, ".*", false)
	for _, in := range cases {
		wantSplit := strings.Split(in, "\n")
		want := make([]matchedLine, 0, len(wantSplit))
		for i, w := range wantSplit {
			want = append(want, matchedLine{No: i + 1, Text: strings.TrimRight(w, "\r")})
		}
		for _, chunk := range []int{1, 2, 3, 64} {
			got, trunc, err := grepStream(&chunkReader{data: []byte(in), n: chunk}, m, 0)
			if err != nil {
				t.Fatalf("%q chunk=%d: %v", in, chunk, err)
			}
			if !reflect.DeepEqual(got, want) || trunc {
				t.Errorf("%q chunk=%d: got %#v want %#v", in, chunk, got, want)
			}
		}
	}
}

func benchText(n int) []byte {
	var sb strings.Builder
	sb.Grow(n * 100)
	for i := 0; i < n; i++ {
		fmt.Fprintf(&sb, "[2026-09-12 10:00:00] INFO component=iot-hub deviceId=%d msg=heartbeat ok\n", i)
	}
	return []byte(sb.String())
}

// Benchmarks show the win: streaming + per-chunk prefilter vs the legacy path.
func BenchmarkGrepStreamLiteral(b *testing.B) {
	data := benchText(20000)
	m, _ := newLineMatcher("deviceId=19999", false)
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		_, _, _ = grepStream(&chunkReader{data: data, n: grepChunkSize}, m, grepMaxHits)
	}
}

func BenchmarkGrepStreamRegexpWithPrefix(b *testing.B) {
	data := benchText(20000)
	m, _ := newLineMatcher(`deviceId=199\d\d`, false)
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		_, _, _ = grepStream(&chunkReader{data: data, n: grepChunkSize}, m, grepMaxHits)
	}
}

func BenchmarkLegacyRefGrep(b *testing.B) {
	data := benchText(20000)
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		_, _ = refGrep(data, "deviceId=19999", false, grepMaxHits)
	}
}

// Real-file benchmarks: the streaming path vs the legacy whole-file read, both
// including the file I/O a recursive search actually pays for.
func benchBigFile(b *testing.B) string {
	b.Helper()
	path := filepath.Join(b.TempDir(), "big.txt")
	if err := os.WriteFile(path, benchText(200000), 0o644); err != nil {
		b.Fatal(err)
	}
	return path
}

func BenchmarkStreamFileNoMatch(b *testing.B) {
	path := benchBigFile(b)
	m, _ := newLineMatcher("needle-absent", false)
	info, err := os.Stat(path)
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(info.Size())
	for b.Loop() {
		f, err := os.Open(path)
		if err != nil {
			b.Fatal(err)
		}
		if _, _, err := grepStreamOpts(f, m, grepMaxHits, grepOptions{bufSize: grepChunkSize}); err != nil {
			b.Fatal(err)
		}
		f.Close()
	}
}

func BenchmarkLegacyWholeReadNoMatch(b *testing.B) {
	path := benchBigFile(b)
	m, _ := newLineMatcher("needle-absent", false)
	info, err := os.Stat(path)
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(info.Size())
	for b.Loop() {
		data, err := os.ReadFile(path)
		if err != nil {
			b.Fatal(err)
		}
		if !utf8.Valid(data) || !m.mayContain(data) {
			continue
		}
		_, _ = refGrep(data, "needle-absent", false, grepMaxHits)
	}
}

// BenchmarkMayContainFilterOut models the common recursive-search case: a file
// with no match is rejected by a single byte scan, never split into lines.
func BenchmarkMayContainFilterOut(b *testing.B) {
	data := benchText(20000)
	m, _ := newLineMatcher("needle-absent", false)
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		if m.mayContain(data) {
			b.Fatal("prefilter should have rejected the file")
		}
	}
}

// Multi-literal alternation: the legacy path has no literal prefix, so it runs
// the regexp on every line; the fast path rejects the file after one Contains
// per literal.
func BenchmarkPrefilterMultiLiteral(b *testing.B) {
	data := benchText(20000)
	m, _ := newLineMatcher("ZZZ|QQQ|XXX", false)
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		if m.mayContain(data) {
			b.Fatal("prefilter should have rejected the file")
		}
	}
}

func BenchmarkLegacyMultiLiteralRegexp(b *testing.B) {
	data := benchText(20000)
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		_, _ = refGrep(data, "ZZZ|QQQ|XXX", false, grepMaxHits)
	}
}

// --- GBK / mixed encoding / binary -----------------------------------------

func joinBytes(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func skipUnlessWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("ANSI decoding uses the Windows ANSI code page")
	}
}

// TestGrepStreamGBKDecode: a GBK file is searchable, Chinese patterns included,
// and the hit reports that its text was decoded.
func TestGrepStreamGBKDecode(t *testing.T) {
	skipUnlessWindows(t)
	data := joinBytes([]byte("boot ok\n"), gbkXinTiao, []byte(" fail\n"), []byte("done\n"))

	m := testMatcher(t, "心跳", false)
	hits, trunc, err := grepStream(&chunkReader{data: data, n: 3}, m, 0)
	if err != nil {
		t.Fatal(err)
	}
	if trunc || len(hits) != 1 {
		t.Fatalf("got %#v trunc=%v, want one hit", hits, trunc)
	}
	if hits[0].No != 2 || hits[0].Text != "心跳 fail" || hits[0].Encoding != "gbk" {
		t.Fatalf("unexpected hit: %#v", hits[0])
	}

	// An ASCII pattern also matches the same GBK line (matched on decoded text).
	m2 := testMatcher(t, "fail", false)
	h2, _, err := grepStream(&chunkReader{data: data, n: 2}, m2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(h2) != 1 || h2[0].No != 2 || h2[0].Text != "心跳 fail" || h2[0].Encoding != "gbk" {
		t.Fatalf("ascii pattern on gbk line: %#v", h2)
	}
}

// TestGrepStreamMixedEncoding: ASCII, UTF-8 and GBK lines in one file are each
// handled by their own encoding.
func TestGrepStreamMixedEncoding(t *testing.T) {
	skipUnlessWindows(t)
	data := joinBytes(
		[]byte("plain ascii\n"),
		[]byte("中文 utf8 ok\n"), // valid UTF-8
		gbkXinTiao, []byte(" gbk line\n"),
	)
	m := testMatcher(t, "ok|gbk line", false)
	hits, _, err := grepStream(&chunkReader{data: data, n: 4}, m, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("got %#v, want 2 hits", hits)
	}
	if hits[0].No != 2 || hits[0].Text != "中文 utf8 ok" || hits[0].Encoding != "" {
		t.Errorf("utf-8 line: %#v", hits[0])
	}
	if hits[1].No != 3 || hits[1].Text != "心跳 gbk line" || hits[1].Encoding != "gbk" {
		t.Errorf("gbk line: %#v", hits[1])
	}
}

// TestGrepStreamDecodeFailedLine: a line that cannot be decoded still reports a
// hit, marked as unreadable - never silently dropped, never returned as mojibake.
func TestGrepStreamDecodeFailedLine(t *testing.T) {
	skipUnlessWindows(t)
	// 0xFF is not valid in the ANSI code page (so decoding fails), and there is
	// no NUL byte (so the file is not treated as binary).
	bad := []byte{0xFF, 'E', 'R', 'R', 'O', 'R'}
	data := joinBytes([]byte("ok\n"), bad, []byte("\n"))
	m := testMatcher(t, "ERROR", false)
	hits, _, err := grepStream(&chunkReader{data: data, n: 2}, m, 0)
	if err != nil {
		t.Fatalf("a decode failure must not abort the scan: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("got %#v, want one hit", hits)
	}
	if hits[0].No != 2 || hits[0].TextError != proto.GrepTextDecodeFailed || hits[0].Text != "" {
		t.Fatalf("unexpected hit: %#v", hits[0])
	}
}

// TestGrepStreamNoGBK: with decoding disabled, unreadable lines simply do not
// take part (the readable ones still match).
func TestGrepStreamNoGBK(t *testing.T) {
	skipUnlessWindows(t)
	data := joinBytes([]byte("ascii ok\n"), gbkXinTiao, []byte(" x\n"))
	m := testMatcher(t, "ok|x", false)
	hits, _, err := grepStreamOpts(&chunkReader{data: data, n: 5}, m, 0, grepOptions{noGBK: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].No != 1 {
		t.Fatalf("got %#v, want only the ASCII line", hits)
	}
}

// TestGrepStreamBinarySkipped: NUL bytes in the head mark a binary file, which
// is reported rather than searched.
func TestGrepStreamBinarySkipped(t *testing.T) {
	data := []byte("MZ\x90\x00\x03\x00\x00\x00ERROR inside\n")
	m := testMatcher(t, "ERROR", false)
	if _, _, err := grepStream(bytes.NewReader(data), m, 0); err != errBinary {
		t.Fatalf("want errBinary, got %v", err)
	}
}

// TestGrepStreamUTF16Rejected: UTF-16 text is reported as undecodable instead of
// being searched as ANSI garbage.
func TestGrepStreamUTF16Rejected(t *testing.T) {
	data := []byte{0xFF, 0xFE, 'E', 0x00, 'R', 0x00}
	m := testMatcher(t, "ERROR", false)
	if _, _, err := grepStream(bytes.NewReader(data), m, 0); err != errNotText {
		t.Fatalf("want errNotText for UTF-16, got %v", err)
	}
}
