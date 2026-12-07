package server

import "testing"

// foldIndex anchors its IndexByte scan on the rarest byte of the needle. The
// benchmarks below are the comparison that choice came from: trying every
// offset, anchoring on the first byte, and anchoring on byteRank's rarest byte.

func foldIndexNaiveRef(h, lit []byte) int {
	for i := 0; i+len(lit) <= len(h); i++ {
		if hasFoldPrefix(h[i:], lit) {
			return i
		}
	}
	return -1
}

var foldVariantNeedles = []string{"zombie-queue", "error", "heartbeat", "deviceid=19999", "timeout"}

// Every anchor must find the same first offset as the exhaustive search, on
// every suffix of the corpus that starts near a line boundary.
func TestFoldIndexAnchorsAgreeWithNaive(t *testing.T) {
	data := foldBenchText()[:40000]
	for _, n := range append(foldVariantNeedles, "info component", "ok\n[", "k", "\n") {
		lit := []byte(n)
		for from := 0; from < len(data); from += 997 {
			h := data[from:]
			want := foldIndexNaiveRef(h, lit)
			for p := range lit {
				if got := foldIndex(h, foldNeedle{lit: lit, anchor: p}); got != want {
					t.Fatalf("needle %q anchor %d from %d: got %d, want %d", n, p, from, got, want)
				}
			}
		}
	}
}

func benchFoldVariant(b *testing.B, find func(h, lit []byte) int) {
	data := foldBenchText()
	for _, n := range foldVariantNeedles {
		lit := []byte(n)
		b.Run(n, func(b *testing.B) {
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				_ = find(data, lit)
			}
		})
	}
}

func BenchmarkFoldIndexNaive(b *testing.B) { benchFoldVariant(b, foldIndexNaiveRef) }
func BenchmarkFoldIndexFirst(b *testing.B) {
	benchFoldVariant(b, func(h, lit []byte) int { return foldIndex(h, foldNeedle{lit: lit}) })
}
func BenchmarkFoldIndexRare(b *testing.B) {
	benchFoldVariant(b, func(h, lit []byte) int { return foldIndex(h, foldNeedle{lit: lit, anchor: rarestByte(lit)}) })
}
