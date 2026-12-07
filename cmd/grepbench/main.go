// grepbench drives the server's grep code path from a standalone process, so it
// can be compared with other command-line search tools on equal terms (both pay
// process startup, both do the real work).
//
// Usage:
//
//	grepbench --gen <dir>                                  # write the test corpus
//	grepbench --pattern P --path F [--iter N] [--max N]    # search, print stats
//
// Hits go to stdout, stats to stderr.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"remote/internal/server"
)

func main() {
	gen := flag.String("gen", "", "generate the test corpus into this directory and exit")
	pattern := flag.String("pattern", "", "search pattern")
	path := flag.String("path", "", "file or directory to search")
	iter := flag.Int("iter", 1, "search N times and report the best")
	maxHits := flag.Int("max", 1000, "hit cap")
	noGBK := flag.Bool("no-gbk", false, "do not decode ANSI/GBK lines")
	flag.Parse()

	if *gen != "" {
		generate(*gen)
		return
	}
	if *pattern == "" || *path == "" {
		flag.Usage()
		os.Exit(2)
	}

	search := func() (hits, skipped int, truncated bool, err error) {
		fi, err := os.Stat(*path)
		if err != nil {
			return 0, 0, false, err
		}
		if !fi.IsDir() {
			h, tr, _, err := server.GrepFileSummary(*path, *pattern, false, *noGBK, *maxHits)
			return h, 0, tr, err
		}
		var sk int
		filepath.WalkDir(*path, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return nil
			}
			h, tr, s, err := server.GrepFileSummary(p, *pattern, false, *noGBK, *maxHits)
			if err != nil {
				return nil
			}
			hits += h
			if s != "" {
				sk++
			}
			if tr {
				truncated = true
			}
			if hits >= *maxHits {
				return filepath.SkipAll
			}
			return nil
		})
		return hits, sk, truncated, nil
	}

	best := time.Duration(1<<62 - 1)
	var hits, skipped int
	var truncated bool
	for i := 0; i < *iter; i++ {
		t0 := time.Now()
		h, sk, tr, err := search()
		d := time.Since(t0)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		if d < best {
			best, hits, skipped, truncated = d, h, sk, tr
		}
	}
	if hits > 0 {
		fmt.Printf("%d hit(s)\n", hits)
	}
	fmt.Fprintf(os.Stderr, "hits=%d skipped=%d truncated=%v time=%.3fms (best of %d)\n",
		hits, skipped, truncated, float64(best.Microseconds())/1000, *iter)
}

func generate(dir string) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		panic(err)
	}
	writeLines(filepath.Join(dir, "big.log"), 600000)
	tree := filepath.Join(dir, "tree")
	if err := os.MkdirAll(tree, 0o755); err != nil {
		panic(err)
	}
	for i := 0; i < 500; i++ {
		writeLines(filepath.Join(tree, fmt.Sprintf("f%03d.log", i)), 200)
	}
	gbk := append([]byte("boot ok\n"), 0xD0, 0xC4, 0xCC, 0xF8) // 心跳 in GBK
	gbk = append(gbk, []byte(" 失败\n")...)
	if err := os.WriteFile(filepath.Join(dir, "gbk.log"), gbk, 0o644); err != nil {
		panic(err)
	}
	fmt.Fprintf(os.Stderr, "corpus written to %s\n", dir)
}

func writeLines(path string, n int) {
	f, err := os.Create(path)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	w := bufio.NewWriterSize(f, 1<<20)
	for i := 0; i < n; i++ {
		fmt.Fprintf(w, "[2026-09-12 10:00:00] INFO component=iot-hub deviceId=%d msg=heartbeat ok latency=12ms\n", i)
	}
	if err := w.Flush(); err != nil {
		panic(err)
	}
}
