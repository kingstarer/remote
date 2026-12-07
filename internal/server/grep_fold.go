package server

import (
	"bytes"
	"regexp/syntax"
	"unicode/utf8"
)

// Case-insensitive search for plain ASCII needles without the regexp engine.
//
// Under (?i) Go's regexp folds Unicode case, and exactly two characters outside
// ASCII fold onto ASCII letters: the Kelvin sign U+212A (onto k/K) and the long
// s U+017F (onto s/S); TestOnlyKelvinSignAndLongSFoldToASCII pins that. So an
// ASCII case-folding search finds every match the regexp would, except where
// the text holds one of those two and the needle holds k or s. Lines like that
// go to the regexp, which keeps the results identical to the regexp path.

var (
	kelvinSign = []byte("K")
	longS      = []byte("ſ")
)

// foldNeedle is one lower-case ASCII literal plus the offset searched for first.
type foldNeedle struct {
	lit    []byte
	anchor int
}

// asciiFoldAlternatives reports whether (?i)pattern is a literal, or an
// alternation of literals, made only of ASCII, and returns them lower-cased.
// It parses the pattern with the (?i) flag applied, so an inline (?-i) in the
// pattern shows up as a literal without FoldCase and is rejected. Anything that
// is not a plain literal (anchors, classes, empty branches, alternations the
// parser factored into a class) is rejected too and stays on the regexp.
func asciiFoldAlternatives(pattern string) ([]foldNeedle, bool) {
	parsed, err := syntax.Parse("(?i)"+pattern, syntax.Perl)
	if err != nil {
		return nil, false
	}
	parsed = parsed.Simplify()
	needleOf := func(sub *syntax.Regexp) (foldNeedle, bool) {
		if sub.Op != syntax.OpLiteral || len(sub.Rune) == 0 || sub.Flags&syntax.FoldCase == 0 {
			return foldNeedle{}, false
		}
		lit := make([]byte, len(sub.Rune))
		for i, r := range sub.Rune {
			// The parser stores the smallest rune of each fold orbit, so the
			// Kelvin sign and long s arrive here as K and S: searching for
			// them in ASCII plus the twin check is the same set of matches.
			if r >= utf8.RuneSelf {
				return foldNeedle{}, false
			}
			b := byte(r)
			if 'A' <= b && b <= 'Z' {
				b += 'a' - 'A'
			}
			lit[i] = b
		}
		return foldNeedle{lit: lit, anchor: rarestByte(lit)}, true
	}
	switch parsed.Op {
	case syntax.OpLiteral:
		n, ok := needleOf(parsed)
		if !ok {
			return nil, false
		}
		return []foldNeedle{n}, true
	case syntax.OpAlternate:
		if len(parsed.Sub) < 2 {
			return nil, false
		}
		out := make([]foldNeedle, 0, len(parsed.Sub))
		for _, sub := range parsed.Sub {
			n, ok := needleOf(sub)
			if !ok {
				return nil, false
			}
			out = append(out, n)
		}
		return out, true
	}
	return nil, false
}

// foldTwinsMatter reports whether any needle holds k or s, the letters that
// non-ASCII text can match under (?i).
func foldTwinsMatter(needles []foldNeedle) bool {
	for _, n := range needles {
		if bytes.IndexByte(n.lit, 'k') >= 0 || bytes.IndexByte(n.lit, 's') >= 0 {
			return true
		}
	}
	return false
}

func hasFoldTwin(b []byte) bool {
	return bytes.Contains(b, kelvinSign) || bytes.Contains(b, longS)
}

// byteRank scores how common a byte is in logs and source text; lower is rarer.
// Letters score higher than their frequency alone suggests because finding one
// case-insensitively takes two scans. Measured against anchoring on the first
// byte (BenchmarkFoldIndex*): same or faster on every needle, 4x on "error".
func byteRank(c byte) int {
	const letters = "etaoinshrdlcumwfgypbvkjxqz" // most to least frequent
	switch {
	case c == ' ':
		return 300
	case 'a' <= c && c <= 'z':
		return 280 - 8*indexOfLetter(letters, c)
	case '0' <= c && c <= '9':
		return 200
	case c == '.' || c == ',' || c == '=' || c == ':' || c == '-' || c == '/' || c == '"':
		return 150
	}
	return 80
}

func indexOfLetter(letters string, c byte) int {
	for i := 0; i < len(letters); i++ {
		if letters[i] == c {
			return i
		}
	}
	return 0
}

func rarestByte(lit []byte) int {
	p := 0
	for i := range lit {
		if byteRank(lit[i]) < byteRank(lit[p]) {
			p = i
		}
	}
	return p
}

// foldIndex returns the first offset in h where n.lit occurs under ASCII case
// folding, or -1. It looks for the anchor byte with IndexByte (both cases for a
// letter) and verifies the whole needle around each candidate, so it allocates
// nothing and spends its time in the vectorised byte scan.
func foldIndex(h []byte, n foldNeedle) int {
	lit, p := n.lit, n.anchor
	last := len(h) - len(lit)
	if last < 0 {
		return -1
	}
	win := h[:last+p+1] // anchor positions that leave room for the whole needle
	c := lit[p]
	if c < 'a' || 'z' < c {
		for i := p; i < len(win); {
			k := indexByteFrom(win, c, i)
			if k < 0 {
				return -1
			}
			if hasFoldPrefix(h[k-p:], lit) {
				return k - p
			}
			i = k + 1
		}
		return -1
	}
	u := c - ('a' - 'A')
	lo, up := indexByteFrom(win, c, p), indexByteFrom(win, u, p)
	for lo >= 0 || up >= 0 {
		k := lo
		if k < 0 || (up >= 0 && up < k) {
			k = up
		}
		if hasFoldPrefix(h[k-p:], lit) {
			return k - p
		}
		if k == lo {
			lo = indexByteFrom(win, c, k+1)
		} else {
			up = indexByteFrom(win, u, k+1)
		}
	}
	return -1
}

func indexByteFrom(h []byte, c byte, from int) int {
	if j := bytes.IndexByte(h[from:], c); j >= 0 {
		return from + j
	}
	return -1
}

// hasFoldPrefix reports whether s starts with lit under ASCII case folding. lit
// is lower-case and s is at least as long.
func hasFoldPrefix(s, lit []byte) bool {
	for i, c := range lit {
		if b := s[i]; b != c && !('A' <= b && b <= 'Z' && b+('a'-'A') == c) {
			return false
		}
	}
	return true
}

func foldContainsAny(h []byte, needles []foldNeedle) bool {
	for _, n := range needles {
		if foldIndex(h, n) >= 0 {
			return true
		}
	}
	return false
}
