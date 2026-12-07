// grepcost 量的是「多关键字查询值不值得优化」这个问题本身，而不是某个算法。
//
// 它走 server 的真实代码路径（server.GrepFileSummary，与 /fs/grep 同一条码），
// 在同一批文件上跑一组关键字数递增的 pattern，然后报告：
//
//   - 每个 pattern 的命中数、耗时、吞吐（MB/s）；
//   - 从 1 个关键字加到 N 个关键字，耗时增加了多少、占总成本的比例。
//
// 最后那个比例就是「换 wu-Manber / BOM / Aho-Corasick 之流」能拿到的**上界**：
// 如果 1→5 个关键字只让总耗时涨 2%，那么无论多模式算法多快，收益天花板也只有 2%。
//
// 用法：
//
//	grepcost                                   # 默认扫当前目录，内置几组场景
//	grepcost -path <目录> -iter 20
//	grepcost -path <目录> -pattern "a|b|c"     # 只测一个 pattern
//
// 这是只读工具：只读取文件，不做任何写入。
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"remote/internal/server"
)

type result struct {
	pattern string
	keys    int
	files   int
	bytes   int64
	hits    int
	skipped int
	dur     time.Duration
}

func main() {
	path := flag.String("path", defaultCorpus(), "文件或目录")
	iter := flag.Int("iter", 10, "每个 pattern 跑 N 次取最快")
	maxHits := flag.Int("max", 1000, "命中上限（与 remote grep 一致）")
	single := flag.String("pattern", "", "只测这一个 pattern（缺省则跑内置场景）")
	flag.Parse()

	if _, err := os.Stat(*path); err != nil {
		fmt.Fprintln(os.Stderr, "path:", err)
		os.Exit(1)
	}

	patterns := []string{*single}
	if *single == "" {
		patterns = builtinPatterns()
	}

	fmt.Printf("语料: %s\n", *path)
	fmt.Printf("iter=%d  maxHits=%d  匹配路径: server.GrepFileSummary（与 /fs/grep 同码）\n\n", *iter, *maxHits)
	fmt.Printf("%-46s %4s %7s %9s %10s %9s\n", "PATTERN", "KEYS", "HITS", "FILES", "TIME", "MB/s")
	fmt.Println(strings.Repeat("-", 92))

	results := make([]result, 0, len(patterns))
	for _, p := range patterns {
		r := run(*path, p, *iter, *maxHits)
		results = append(results, r)
		mbps := float64(r.bytes) / (1024 * 1024) / r.dur.Seconds()
		fmt.Printf("%-46s %4d %7d %9d %10s %9.1f\n",
			truncate(p, 46), r.keys, r.hits, r.files,
			fmt.Sprintf("%.3fms", float64(r.dur.Microseconds())/1000), mbps)
	}

	reportIncrease(results)
}

// reportIncrease answers the question the table exists for: how much does the
// number of keywords actually cost?
func reportIncrease(rs []result) {
	if len(rs) < 2 {
		return
	}
	base := rs[0]
	var worst result
	for _, r := range rs {
		if r.keys > worst.keys {
			worst = r
		}
	}
	if worst.keys <= base.keys {
		return
	}
	delta := worst.dur - base.dur
	pct := 0.0
	if base.dur > 0 {
		pct = float64(delta) / float64(base.dur) * 100
	}
	fmt.Println()
	fmt.Printf("关键字 %d → %d：耗时 %v → %v（%+v, %+.0f%%）\n",
		base.keys, worst.keys, base.dur, worst.dur, delta, pct)
	fmt.Println("这就是「换多模式匹配算法」的收益上界：算法再快也不可能超过把这份增量全部消掉。")
	fmt.Println("其余时间都在遍历文件、开文件、读字节与逐行处理上，与匹配算法无关。")
}

func run(path, pattern string, iter, maxHits int) result {
	r := result{pattern: pattern, keys: countKeys(pattern)}

	// 收集文件清单（遍历成本单独发生一次，不混进搜索耗时）
	var files []string
	fi, err := os.Stat(path)
	if err != nil {
		return r
	}
	if fi.IsDir() {
		_ = filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				files = append(files, p)
			}
			return nil
		})
	} else {
		files = append(files, path)
	}
	r.files = len(files)

	var best time.Duration = 1<<62 - 1
	for i := 0; i < iter; i++ {
		hits, skipped, bytes := 0, 0, int64(0)
		t0 := time.Now()
		for _, f := range files {
			if st, err := os.Stat(f); err == nil {
				bytes += st.Size()
			}
			h, _, s, err := server.GrepFileSummary(f, pattern, false, false, maxHits)
			if err != nil {
				continue
			}
			hits += h
			if s != "" {
				skipped++
			}
			if hits >= maxHits {
				break // 与 /fs/grep 一样：够了就停
			}
		}
		d := time.Since(t0)
		if d < best {
			best = d
			r.hits, r.skipped, r.bytes = hits, skipped, bytes
		}
	}
	r.dur = best
	return r
}

// countKeys counts the alternatives in a pattern the way remote grep treats
// them: a plain literal is one keyword, "a|b|c" is three.
func countKeys(p string) int {
	if !strings.ContainsAny(p, "|") {
		return 1
	}
	return len(strings.Split(p, "|"))
}

func builtinPatterns() []string {
	// 同一条链上关键字数递增，用来看"关键字个数"本身的成本；
	// 前两组故意都不存在，免得被命中早停掩盖（早停会让耗时趋近于 0）。
	return []string{
		"ZZZ_NOPE_A",                       // 1 个关键字
		"ZZZ_NOPE_A|ZZZ_NOPE_B|ZZZ_NOPE_C", // 3 个
		"ZZZ_NOPE_A|ZZZ_NOPE_B|ZZZ_NOPE_C|ZZZ_NOPE_D|ZZZ_NOPE_E", // 5 个
		"func",                            // 常见词，命中较多
		"func|return|error|string|struct", // 常见词多关键字
	}
}

// defaultCorpus 是没给 -path 时扫的目录：当前目录。换一份语料，builtinPatterns
// 里那两组"常见词"的命中率就变了——结论只在同一份语料内部可比。
func defaultCorpus() string { return "." }

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}
