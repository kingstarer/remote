package server

import (
	"fmt"
	"strings"
	"testing"
)

// foldBenchText is a 20000-line log with an "ERROR … Timeout" line every 5000
// lines, so a case-insensitive search has realistic no-hit, sparse and dense
// needles to measure against.
func foldBenchText() []byte {
	var sb strings.Builder
	sb.Grow(20000 * 100)
	for i := 0; i < 20000; i++ {
		if i%5000 == 2500 {
			fmt.Fprintf(&sb, "[2026-09-12 10:00:00] ERROR component=iot-hub deviceId=%d msg=Connection Timeout\n", i)
			continue
		}
		fmt.Fprintf(&sb, "[2026-09-12 10:00:00] INFO component=iot-hub deviceId=%d msg=heartbeat ok\n", i)
	}
	return []byte(sb.String())
}

func benchFoldGrep(b *testing.B, pattern string) {
	data := foldBenchText()
	m, err := newLineMatcher(pattern, true)
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		_, _, _ = grepStream(&chunkReader{data: data, n: grepChunkSize}, m, grepMaxHits)
	}
}

// The needles differ in what the matcher has to do: no letter k or s (pure ASCII
// folding is exact), containing k or s (the Kelvin sign and long s also fold to
// them), sparse and dense hits, an alternation, and a needle that starts with a
// letter but is mostly digits.
func BenchmarkGrepFoldNoMatch(b *testing.B)   { benchFoldGrep(b, "zombie-queue") }
func BenchmarkGrepFoldNoMatchKS(b *testing.B) { benchFoldGrep(b, "disk-full") }
func BenchmarkGrepFoldSparse(b *testing.B)    { benchFoldGrep(b, "error") }
func BenchmarkGrepFoldSparseAlt(b *testing.B) { benchFoldGrep(b, "timeout|refused") }
func BenchmarkGrepFoldDense(b *testing.B)     { benchFoldGrep(b, "heartbeat") }
func BenchmarkGrepFoldDigits(b *testing.B)    { benchFoldGrep(b, "deviceid=19999") }
