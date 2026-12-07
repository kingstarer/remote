package proto

// MAC handling lives here rather than with any one authentication scheme: the
// address is a property of the link, and both enrollment and verification have
// to agree on exactly one spelling of it.

// NormalizeMAC canonicalizes a MAC address to upper-case dash form
// (00-00-5E-00-53-2A). Accepts "-", ":", "." and whitespace as separators and
// either case; anything that is not 12 hex digits is rejected. Normalizing at
// both enrollment and verification time means only one spelling ever reaches a
// comparison.
func NormalizeMAC(s string) (string, bool) {
	clean := make([]byte, 0, 12)
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '-', ':', '.', ' ', '\t':
			continue
		default:
			clean = append(clean, c)
		}
	}
	if len(clean) != 12 {
		return "", false
	}
	out := make([]byte, 0, 17)
	for i, c := range clean {
		h := upperHex(c)
		if h == 0 {
			return "", false
		}
		if i > 0 && i%2 == 0 {
			out = append(out, '-')
		}
		out = append(out, h)
	}
	return string(out), true
}

func upperHex(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c
	case c >= 'a' && c <= 'f':
		return c - 'a' + 'A'
	case c >= 'A' && c <= 'F':
		return c
	}
	return 0
}

// MacEquals compares two MACs under normalization. Two empty values are NOT
// equal: "no MAC" is not a credential.
func MacEquals(a, b string) bool {
	na, oka := NormalizeMAC(a)
	nb, okb := NormalizeMAC(b)
	if !oka || !okb {
		return false
	}
	return na == nb
}
