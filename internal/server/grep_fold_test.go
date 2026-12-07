package server

import (
	"math/rand/v2"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// oldFoldMatcher is exactly what newLineMatcher built for -i before the ASCII
// folding path existed: the (?i) regexp plus its literal prefix. It is the
// oracle every case-insensitive result is compared against.
func oldFoldMatcher(t *testing.T, pattern string) *lineMatcher {
	t.Helper()
	re, err := regexp.Compile("(?i)" + pattern)
	if err != nil {
		t.Fatalf("compile %q: %v", pattern, err)
	}
	m := &lineMatcher{re: re}
	if prefix, _ := re.LiteralPrefix(); prefix != "" {
		m.prefix = []byte(prefix)
	}
	return m
}

// The folding path is exact only if no character outside ASCII folds to an
// ASCII letter except the two it checks for. Unicode could add one; this fails
// if it does.
func TestOnlyKelvinSignAndLongSFoldToASCII(t *testing.T) {
	var got []rune
	for r := rune(utf8.RuneSelf); r <= unicode.MaxRune; r++ {
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < utf8.RuneSelf {
				got = append(got, r)
				break
			}
		}
	}
	if want := []rune{0x017F, 0x212A}; !reflect.DeepEqual(got, want) {
		t.Fatalf("non-ASCII runes folding to ASCII = %U, want %U", got, want)
	}
}

func TestFoldPathIsTakenOnlyForASCIILiterals(t *testing.T) {
	for _, c := range []struct {
		pattern string
		fold    bool
	}{
		{"error", true},
		{"ERROR", true},
		{"deviceid=19999", true},
		{"timeout|refused", true},
		{"a b", true},
		{"\u212A", true}, // the Kelvin sign folds to k: an ASCII search plus the twin check
		{"中文", false},
		{"error|中文", false},
		{"err.r", false},
		{"^error", false},
		{"error|", false},
		{"(?-i)Error", false},
		{"a|b", false},     // the parser turns it into a character class
		{"abc|abd", false}, // factored into ab[cd]
	} {
		m := testMatcher(t, c.pattern, true)
		if got := m.fold != nil; got != c.fold {
			t.Errorf("%q: fold path = %v, want %v", c.pattern, got, c.fold)
		}
	}
	if m := testMatcher(t, "error", false); m.fold != nil {
		t.Error("a case-sensitive search took the folding path")
	}
}

// foldCorpus mixes ASCII case variants, the Kelvin sign and long s, other
// non-ASCII text, a GBK line, an undecodable line, CRLF and blank lines.
func foldCorpus() []byte {
	lines := [][]byte{
		[]byte("ERROR x"), []byte("error"), []byte("ErRoR\r"), []byte("no hit here"),
		[]byte("TASK done"), []byte("TA\u212AK"), []byte("ta\u212Ak"), []byte("\u017Fuccess"),
		[]byte("DI\u017FK full"), []byte("di\u017Fk"), []byte("\u212A"), []byte("k"), []byte("S"),
		[]byte("中文 error"), []byte("é ERROR é"), []byte(""), []byte("123ABC"), []byte("123abc\r"),
		[]byte("Timeout waiting"), []byte("connection REFUSED"), []byte("deviceId=19999 ok"),
		joinBytes(gbkXinTiao, []byte(" ERROR 123abc")),
		{0xFF, '1', '2', '3', 'A', 'B', 'C', ' ', 'e', 'r', 'r', 'o', 'r'},
	}
	var out []byte
	for i := 0; i < 3; i++ {
		for _, l := range lines {
			out = append(out, l...)
			out = append(out, '\n')
		}
	}
	return out
}

// Whole-stream equality with the old path: hits, line numbers, decoded text,
// GBK and undecodable flags, and truncation, across chunk boundaries and caps.
func TestFoldGrepMatchesRegexpPath(t *testing.T) {
	data := foldCorpus()
	patterns := []string{
		"error", "ERROR", "eRRor", "k", "s", "task", "disk", "disk|error", "timeout|refused",
		"deviceid=19999", "123abc", "a b", "zombie-queue", "\u212A", "\u017F", "\u212Ak",
		"中文", "err.r", "^error", "(?-i)Error",
	}
	for _, p := range patterns {
		fast, old := testMatcher(t, p, true), oldFoldMatcher(t, p)
		for _, chunk := range []int{1, 2, 3, 7, 64, grepChunkSize} {
			for _, max := range []int{0, 2} {
				want, wantTrunc, wantErr := grepStream(&chunkReader{data: data, n: chunk}, old, max)
				got, gotTrunc, gotErr := grepStream(&chunkReader{data: data, n: chunk}, fast, max)
				if !reflect.DeepEqual(got, want) || gotTrunc != wantTrunc || gotErr != wantErr {
					t.Fatalf("%q chunk=%d max=%d:\n got  %#v %v %v\n want %#v %v %v",
						p, chunk, max, got, gotTrunc, gotErr, want, wantTrunc, wantErr)
				}
			}
		}
	}
}

// Randomised line-level equality on an alphabet dense with the risky cases:
// letters that have Unicode twins, their twins, other letters, digits and
// punctuation.
func TestFoldMatchLineMatchesRegexpRandom(t *testing.T) {
	rng := rand.New(rand.NewPCG(20260914, 7))
	needleAlphabet := []string{"a", "E", "k", "K", "s", "S", "z", "1", "=", "-", " "}
	textAlphabet := append(append([]string{}, needleAlphabet...), "\u212A", "\u017F", "é", "中", "\r")
	pick := func(alpha []string, n int) string {
		var sb strings.Builder
		for i := 0; i < n; i++ {
			sb.WriteString(alpha[rng.IntN(len(alpha))])
		}
		return sb.String()
	}
	lines := make([][]byte, 200)
	for i := range lines {
		lines[i] = []byte(pick(textAlphabet, rng.IntN(12)))
	}
	for i := 0; i < 1500; i++ {
		p := regexp.QuoteMeta(pick(needleAlphabet, 1+rng.IntN(4)))
		if rng.IntN(3) == 0 {
			p += "|" + regexp.QuoteMeta(pick(needleAlphabet, 1+rng.IntN(4)))
		}
		fast, old := testMatcher(t, p, true), oldFoldMatcher(t, p)
		for _, l := range lines {
			if got, want := fast.matchLine(l), old.matchLine(l); got != want {
				t.Fatalf("pattern %q line %q: matchLine = %v, regexp says %v", p, l, got, want)
			}
			if old.matchLine(l) && !fast.mayContain(l) {
				t.Fatalf("pattern %q line %q: prefilter rejected a matching line", p, l)
			}
			if got, want := fast.matchRaw(l), old.matchRaw(l); got != want {
				t.Fatalf("pattern %q line %q: matchRaw = %v, old = %v", p, l, got, want)
			}
		}
	}
}
