package server

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeSmallFilesTree lays out files of 40 short lines each: every tenth line
// holds "ERROR" (dense), and the first line of every hundredth file holds
// "RAREHIT" (sparse). One tree serves all three needles.
func writeSmallFilesTree(b *testing.B, dir string, files int) {
	b.Helper()
	for i := 0; i < files; i++ {
		var sb strings.Builder
		for l := 0; l < 40; l++ {
			switch {
			case l == 0 && i%100 == 0:
				fmt.Fprintf(&sb, "RAREHIT in file %d\n", i)
			case l%10 == 0:
				fmt.Fprintf(&sb, "ERROR in file %d line %d\n", i, l)
			default:
				fmt.Fprintf(&sb, "filler %d %d\n", i, l)
			}
		}
		p := filepath.Join(dir, fmt.Sprintf("f%04d.log", i))
		if err := os.WriteFile(p, []byte(sb.String()), 0o644); err != nil {
			b.Fatal(err)
		}
	}
}

// A recursive grep over 5000 small files with the handler's default cap: no
// hit, 50 hits, and far more hits than the cap. With files this small the
// per-file overhead — open, buffers, the line sink — is most of the cost.
func BenchmarkGrepSmallFiles(b *testing.B) {
	dir := b.TempDir()
	writeSmallFilesTree(b, dir, 5000)
	targets := collectGrepFiles(b, dir)
	for _, c := range []struct{ name, pattern string }{
		{"nohit", "zombie-queue"},
		{"sparse", "RAREHIT"},
		{"dense", "ERROR"},
	} {
		m, err := newLineMatcher(c.pattern, false)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = mergeGrepJobs(runGrepJobs(targets, m, grepMaxHits, grepFileOpts{}, 0), grepMaxHits)
			}
		})
	}
}
