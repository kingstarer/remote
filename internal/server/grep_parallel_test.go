package server

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"remote/internal/proto"
)

// Parallel grep must not change what a caller sees. The strongest statement of
// that is equivalence: the pool and the serial baseline produce byte-identical
// responses, including order, truncation and skips.

// writeGrepTree lays out n files under dir, each with hits every tenth line.
func writeGrepTree(t testing.TB, dir string, files, lines int, needle string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < files; i++ {
		var sb strings.Builder
		for l := 0; l < lines; l++ {
			if l%10 == 0 {
				fmt.Fprintf(&sb, "%s in file %d line %d\n", needle, i, l)
			} else {
				fmt.Fprintf(&sb, "filler %d %d\n", i, l)
			}
		}
		p := filepath.Join(dir, fmt.Sprintf("f%03d.log", i))
		if err := os.WriteFile(p, []byte(sb.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// collectGrepFiles mirrors what the handler does in phase 1: WalkDir order,
// which is lexical, so the "walk order" the results must follow is well defined.
func collectGrepFiles(t testing.TB, dir string) []grepTarget {
	t.Helper()
	var targets []grepTarget
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		targets = append(targets, grepTarget{file: p, size: dirEntrySize(d)})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return targets
}

// The size carried from the walk must actually be used, and an unknown one must
// fall back to a stat: that is the whole point of passing it in.
func TestGrepJobUsesSizeFromWalk(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.log")
	if err := os.WriteFile(path, []byte("ERROR\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := newLineMatcher("ERROR", false)
	if err != nil {
		t.Fatal(err)
	}
	const limit = 1024

	// A truthful size: the file is searched.
	j := grepJob{file: path, size: 6}
	searchFile(&j, m, 10, grepFileOpts{maxFileSize: limit})
	if len(j.hits) != 1 {
		t.Fatalf("with a truthful size: hits=%d, want 1", len(j.hits))
	}

	// A size over the limit must be honoured without reading the file — this is
	// what proves the walk-supplied size is the one being judged.
	j = grepJob{file: path, size: 4096}
	searchFile(&j, m, 10, grepFileOpts{maxFileSize: limit})
	if j.reason != proto.GrepSkipTooLarge {
		t.Fatalf("an oversized stated size gave reason %q, want %q", j.reason, proto.GrepSkipTooLarge)
	}

	// Unknown falls back to the real size, so the file is searched normally.
	j = grepJob{file: path, size: grepSizeUnknown}
	searchFile(&j, m, 10, grepFileOpts{maxFileSize: limit})
	if len(j.hits) != 1 {
		t.Fatalf("with an unknown size: hits=%d, want 1", len(j.hits))
	}

	// An unknown size on a missing file stays a quiet skip, as before.
	j = grepJob{file: filepath.Join(dir, "absent.log"), size: grepSizeUnknown}
	searchFile(&j, m, 10, grepFileOpts{})
	if j.reason != "" || len(j.hits) != 0 {
		t.Fatalf("missing file: reason=%q hits=%d", j.reason, len(j.hits))
	}
}

// A wrong size here would fail silently: the search still returns the right
// hits, just reading a byte at a time. So it is worth pinning the directory
// entry against a real stat.
func TestDirEntrySizeMatchesStat(t *testing.T) {
	dir := t.TempDir()
	body := []byte(strings.Repeat("ERROR filler line\n", 100))
	if err := os.WriteFile(filepath.Join(dir, "a.log"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	checked := 0
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		fi, serr := os.Stat(p)
		if serr != nil {
			t.Fatal(serr)
		}
		if got := dirEntrySize(d); got != fi.Size() {
			t.Errorf("%s: dirEntrySize = %d, stat says %d", p, got, fi.Size())
		}
		checked++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked != 1 {
		t.Fatalf("checked %d files, want 1", checked)
	}
}

func TestGrepJobsEquivalentToSerial(t *testing.T) {
	dir := t.TempDir()
	writeGrepTree(t, dir, 24, 60, "ERROR")
	files := collectGrepFiles(t, dir)
	m, err := newLineMatcher("ERROR", false)
	if err != nil {
		t.Fatal(err)
	}
	const max = 137 // deliberately not a multiple of anything

	serial := mergeGrepJobs(runGrepJobs(files, m, max, grepFileOpts{}, 1), max)
	parallel := mergeGrepJobs(runGrepJobs(files, m, max, grepFileOpts{}, 0), max)

	if len(serial.Hits) != len(parallel.Hits) {
		t.Fatalf("hit count differs: serial %d, parallel %d", len(serial.Hits), len(parallel.Hits))
	}
	for i := range serial.Hits {
		if serial.Hits[i] != parallel.Hits[i] {
			t.Fatalf("hit %d differs:\n serial   %+v\n parallel %+v", i, serial.Hits[i], parallel.Hits[i])
		}
	}
	if serial.Truncated != parallel.Truncated {
		t.Fatalf("truncation flag differs: serial %v, parallel %v", serial.Truncated, parallel.Truncated)
	}
	if serial.SkippedCount != parallel.SkippedCount || len(serial.Skipped) != len(parallel.Skipped) {
		t.Fatalf("skip accounting differs: serial %d/%d, parallel %d/%d",
			serial.SkippedCount, len(serial.Skipped), parallel.SkippedCount, len(parallel.Skipped))
	}
}

// Results come back in walk order, not in whatever order the goroutines
// happened to finish — a recursive grep must be reproducible.
func TestGrepJobsKeepsWalkOrder(t *testing.T) {
	dir := t.TempDir()
	writeGrepTree(t, dir, 16, 30, "ERROR")
	files := collectGrepFiles(t, dir)
	m, err := newLineMatcher("ERROR", false)
	if err != nil {
		t.Fatal(err)
	}
	resp := mergeGrepJobs(runGrepJobs(files, m, grepMaxHits, grepFileOpts{}, 0), grepMaxHits)
	seen := -1
	for _, h := range resp.Hits {
		idx := -1
		for i, f := range files {
			if f.file == h.File {
				idx = i
				break
			}
		}
		if idx < 0 {
			t.Fatalf("hit from an unknown file: %s", h.File)
		}
		if idx < seen {
			t.Fatalf("hits are out of walk order: %s came after a later file", h.File)
		}
		seen = idx
	}
}

func TestGrepJobsGlobalCapIsEnforcedOnce(t *testing.T) {
	dir := t.TempDir()
	writeGrepTree(t, dir, 8, 100, "ERROR") // 10 hits per file, 80 in total
	files := collectGrepFiles(t, dir)
	m, err := newLineMatcher("ERROR", false)
	if err != nil {
		t.Fatal(err)
	}
	const max = 7
	resp := mergeGrepJobs(runGrepJobs(files, m, max, grepFileOpts{}, 0), max)
	if len(resp.Hits) != max {
		t.Fatalf("got %d hits with cap %d (workers must not each spend the full budget)", len(resp.Hits), max)
	}
	if !resp.Truncated {
		t.Fatal("truncation flag not set although more hits existed")
	}
}

func TestGrepJobsRecordsSkipReasons(t *testing.T) {
	dir := t.TempDir()
	writeGrepTree(t, dir, 3, 20, "ERROR")
	big := filepath.Join(dir, "big.log")
	if err := os.WriteFile(big, []byte(strings.Repeat("ERROR big\n", 5000)), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin.dat")
	if err := os.WriteFile(bin, []byte("ERROR\x00\x01binary\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	files := collectGrepFiles(t, dir)
	m, err := newLineMatcher("ERROR", false)
	if err != nil {
		t.Fatal(err)
	}
	resp := mergeGrepJobs(runGrepJobs(files, m, grepMaxHits, grepFileOpts{maxFileSize: 1024}, 0), grepMaxHits)

	reasons := map[string]string{}
	for _, s := range resp.Skipped {
		reasons[filepath.Base(s.File)] = s.Reason
	}
	if reasons["big.log"] != proto.GrepSkipTooLarge {
		t.Errorf("big.log reason = %q", reasons["big.log"])
	}
	if reasons["bin.dat"] != proto.GrepSkipBinary {
		t.Errorf("bin.dat reason = %q", reasons["bin.dat"])
	}
	if resp.SkippedCount != 2 {
		t.Errorf("SkippedCount = %d, want 2", resp.SkippedCount)
	}
}

// A single file (or a test asking for one worker) must still go through the
// same code path, without the pool: that is the guard against "parallel only
// works for directories".
func TestGrepJobsSingleFile(t *testing.T) {
	dir := t.TempDir()
	writeGrepTree(t, dir, 1, 25, "ERROR")
	files := collectGrepFiles(t, dir)
	if len(files) != 1 {
		t.Fatalf("fixture has %d files", len(files))
	}
	m, err := newLineMatcher("ERROR", false)
	if err != nil {
		t.Fatal(err)
	}
	resp := mergeGrepJobs(runGrepJobs(files, m, grepMaxHits, grepFileOpts{}, 0), grepMaxHits)
	if len(resp.Hits) != 3 { // lines 0, 10, 20
		t.Fatalf("single-file hits = %d, want 3", len(resp.Hits))
	}
}

// A run that spends the hit budget before visiting every file must still report
// the files it never searched. The pool used to return from the worker at that
// point, abandoning the rest of the list, so a capped recursive grep answered
// with an empty skipped list while the serial path listed it in full — which
// reads to the caller as "nothing was skipped".
func TestGrepJobsCappedRunStillReportsSkips(t *testing.T) {
	dir := t.TempDir()
	// The hits live in the low-sorted files, so the budget is spent long before
	// the pool reaches the two files that can only ever be skipped.
	writeGrepTree(t, dir, 10, 50, "ERROR") // 5 hits per file
	big := filepath.Join(dir, "z_big.log")
	if err := os.WriteFile(big, []byte(strings.Repeat("filler line\n", 400)), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "z_bin.dat")
	if err := os.WriteFile(bin, []byte("ERROR\x00\x01binary\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	files := collectGrepFiles(t, dir)
	m, err := newLineMatcher("ERROR", false)
	if err != nil {
		t.Fatal(err)
	}
	const max = 5 // one file alone spends the whole budget
	opts := grepFileOpts{maxFileSize: 1024}

	serial := mergeGrepJobs(runGrepJobs(files, m, max, opts, 1), max)
	if serial.SkippedCount != 2 {
		t.Fatalf("serial SkippedCount = %d, want 2 (fixture): %+v", serial.SkippedCount, serial.Skipped)
	}
	// Every pool size must agree with that baseline. The small sizes matter as
	// much as the full one: they interleave probes and searches differently,
	// which is exactly where the abandoned-file bug used to hide.
	for _, workers := range []int{2, 3, 8} {
		parallel := mergeGrepJobs(runGrepJobs(files, m, max, opts, workers), max)
		if parallel.SkippedCount != serial.SkippedCount || len(parallel.Skipped) != len(serial.Skipped) {
			t.Fatalf("workers=%d: skip accounting differs: serial %d/%d, parallel %d/%d",
				workers, serial.SkippedCount, len(serial.Skipped), parallel.SkippedCount, len(parallel.Skipped))
		}
		for i := range serial.Skipped {
			if serial.Skipped[i] != parallel.Skipped[i] {
				t.Fatalf("workers=%d: skipped[%d] differs:\n serial   %+v\n parallel %+v",
					workers, i, serial.Skipped[i], parallel.Skipped[i])
			}
		}
		reasons := map[string]string{}
		for _, s := range parallel.Skipped {
			reasons[filepath.Base(s.File)] = s.Reason
		}
		if reasons["z_big.log"] != proto.GrepSkipTooLarge || reasons["z_bin.dat"] != proto.GrepSkipBinary {
			t.Fatalf("workers=%d: capped run lost a skip reason: %+v", workers, parallel.Skipped)
		}
		if len(parallel.Hits) != max || !parallel.Truncated {
			t.Fatalf("workers=%d: capped run returned %d hits (truncated %v), want %d and true",
				workers, len(parallel.Hits), parallel.Truncated, max)
		}
	}
}

// The probe must reach the same verdict as the searching read path, or a capped
// run and an uncapped one would disagree on which files were skipped.
func TestClassifyHeadMatchesStreamVerdict(t *testing.T) {
	m, err := newLineMatcher("ERROR", false)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		head []byte
		want string
	}{
		{"plain text", []byte("ERROR plain text\n"), ""},
		{"nul byte", []byte("ERR\x00OR\n"), proto.GrepSkipBinary},
		{"utf16 bom", []byte("\xff\xfeE\x00R\x00R\x00O\x00R\x00\n\x00"), proto.GrepSkipUndecodable},
	}
	for _, c := range cases {
		got := classifyHead(c.head)
		if got != c.want {
			t.Errorf("%s: classifyHead = %q, want %q", c.name, got, c.want)
		}
		// The same bytes, asked of the path that actually searches.
		_, _, serr := grepStream(bytes.NewReader(c.head), m, grepMaxHits)
		streamed := ""
		switch serr {
		case nil:
		case errBinary:
			streamed = proto.GrepSkipBinary
		case errNotText:
			streamed = proto.GrepSkipUndecodable
		default:
			t.Fatalf("%s: unexpected stream error %v", c.name, serr)
		}
		if streamed != got {
			t.Errorf("%s: the stream reports %q but classifyHead says %q", c.name, streamed, got)
		}
	}
}

func benchGrepJobs(b *testing.B, workers int) {
	dir := b.TempDir()
	writeGrepTree(b, dir, 96, 400, "ERROR")
	files := collectGrepFiles(b, dir)
	m, err := newLineMatcher("ERROR", false)
	if err != nil {
		b.Fatal(err)
	}
	// A cap this large keeps every file in play, so the benchmark measures the
	// search itself rather than the early-exit path.
	const bigCap = 1 << 30
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = mergeGrepJobs(runGrepJobs(files, m, bigCap, grepFileOpts{}, workers), bigCap)
	}
}

func BenchmarkGrepJobsSerial(b *testing.B)   { benchGrepJobs(b, 1) }
func BenchmarkGrepJobsParallel(b *testing.B) { benchGrepJobs(b, 0) }

// A recursive grep over thousands of small files is the shape where per-file
// overhead (stat, buffer sizing) rivals the matching itself.
func benchGrepManyFiles(b *testing.B, files, lines, max int) {
	dir := b.TempDir()
	writeGrepTree(b, dir, files, lines, "ERROR")
	targets := collectGrepFiles(b, dir)
	m, err := newLineMatcher("ERROR", false)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	collected := 0
	for i := 0; i < b.N; i++ {
		jobs := runGrepJobs(targets, m, max, grepFileOpts{}, 0)
		for _, j := range jobs {
			collected += len(j.hits)
		}
		_ = mergeGrepJobs(jobs, max)
	}
	// Hits the pool produced versus the cap it was given: with a tight cap the
	// excess is pure waste, allocated and then dropped by the merge.
	b.ReportMetric(float64(collected)/float64(b.N), "hits-collected")
}

func BenchmarkGrepJobsManySmallFiles(b *testing.B)  { benchGrepManyFiles(b, 5000, 40, 1<<30) }
func BenchmarkGrepJobsCappedManyFiles(b *testing.B) { benchGrepManyFiles(b, 5000, 100, 100) }

// Capped with dense hits: each file holds far more hits than the whole budget,
// so a pool that hands every worker the full cap collects a multiple of it and
// throws most of that away at merge time.
func BenchmarkGrepJobsCappedDenseHits(b *testing.B) { benchGrepManyFiles(b, 64, 2000, 100) }
