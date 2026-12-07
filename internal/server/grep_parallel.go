package server

import (
	"os"
	"runtime"
	"sync"
	"sync/atomic"

	"remote/internal/proto"
)

// Multi-file grep runs a worker pool over the file list. The win comes from
// overlapping the two costs: reading is IO-bound while matching is CPU-bound,
// so N files that took N×t serially finish in roughly the time of a single
// file plus the tail of the last one.
//
// Two properties are preserved deliberately, because they are what callers
// (and the AI reading the output) rely on:
//
//   - the result order equals the walk order, never the scheduling order, so a
//     recursive grep returns the same list on every run;
//   - the global hit cap still holds: once max hits are found, the remaining
//     files are still visited (so their skip reasons are reported) but not
//     searched. Visiting costs one head read, not a full read plus match.
//
// The shared lineMatcher is safe to use from all workers: regexp.Regexp
// documents concurrent use, and the literal/prefix fast paths are read-only.

// grepFileOpts is the per-file policy handed to the workers.
type grepFileOpts struct {
	noGBK       bool
	maxFileSize int64        // 0 => no limit
	scratch     *grepScratch // set per worker by runGrepJobs; nil => allocate per file
}

// grepSizeUnknown marks a target whose size the walk could not supply, so the
// worker has to stat it.
const grepSizeUnknown int64 = -1

// grepTarget is one file to search. The walk already holds a DirEntry for every
// file it collects, and asking it for the size costs nothing on Windows (the
// directory listing carries it), so the size travels with the path and the pool
// does not have to stat each file a second time.
type grepTarget struct {
	file string
	size int64 // grepSizeUnknown => stat it in the worker
}

// grepJob is one file's outcome, stored in the slot matching its position in
// the input list — that index is what keeps the response ordered.
type grepJob struct {
	file      string
	size      int64
	reason    string // proto.GrepSkip* when the file was not searched
	hits      []proto.GrepHit
	truncated bool
}

// grepWorkers sizes the pool. Matching is CPU-bound, so a small multiple of
// cores is the useful range; the cap keeps one recursive grep from swamping a
// machine that has other work. There is never a reason for more workers than
// files.
func grepWorkers(files int) int {
	w := runtime.NumCPU()
	if w > 8 {
		w = 8
	}
	if w > files {
		w = files
	}
	if w < 1 {
		w = 1
	}
	return w
}

// runGrepJobs searches the targets concurrently, each outcome landing in its own
// slot. workers <= 0 picks a size from the CPU count; tests pass 1 to get the
// serial baseline for comparison.
func runGrepJobs(targets []grepTarget, m *lineMatcher, max int, opts grepFileOpts, workers int) []grepJob {
	jobs := make([]grepJob, len(targets))
	for i, t := range targets {
		jobs[i].file, jobs[i].size = t.file, t.size
	}
	if workers <= 0 {
		workers = grepWorkers(len(targets))
	}
	if workers <= 1 {
		opts.scratch = new(grepScratch)
		for i := range jobs {
			searchFile(&jobs[i], m, max, opts)
		}
		return jobs
	}
	var next int64 = -1
	var found int64
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(opts grepFileOpts) {
			defer wg.Done()
			opts.scratch = new(grepScratch) // this worker's own; never shared
			for {
				i := int(atomic.AddInt64(&next, 1))
				if i >= len(jobs) {
					return
				}
				// Budget spent: search nothing more, but still visit the file
				// so its skip reason reaches the caller. Returning here
				// instead would abandon every remaining file, and a capped
				// recursive grep would then answer with an empty skipped list
				// while the serial path reported it in full.
				//
				// The budget is deliberately the whole cap rather than what is
				// left of it: workers start concurrently and all read the same
				// pre-search count, so a decremented budget would still let the
				// first batch through, while a claim-and-refund scheme that did
				// bound it buys nothing measurable — a file past the cap is
				// probed anyway, and probing reads as much as searching does on
				// anything smaller than a chunk.
				if atomic.LoadInt64(&found) >= int64(max) {
					probeFile(&jobs[i], opts)
					continue
				}
				searchFile(&jobs[i], m, max, opts)
				atomic.AddInt64(&found, int64(len(jobs[i].hits)))
			}
		}(opts)
	}
	wg.Wait()
	return jobs
}

// grepFileHead runs the checks that need no read: the file must exist, must not
// be a directory and must fit the caller's size limit. ok=false means the file
// must not be searched; reason then holds the skip reason to report, which is
// proto.GrepSkipTooLarge only when the size limit was the cause.
//
// size may be grepSizeUnknown, in which case the file is stat'ed here (callers
// that already know the size from the directory walk pass it in).
func grepFileHead(file string, size int64, opts grepFileOpts) (int64, string, bool) {
	if size == grepSizeUnknown {
		fi, err := os.Stat(file)
		if err != nil || fi.IsDir() {
			return 0, "", false
		}
		size = fi.Size()
	}
	if opts.maxFileSize > 0 && size > opts.maxFileSize {
		return size, proto.GrepSkipTooLarge, false
	}
	return size, "", true
}

// grepHeadSize sizes the first read of one file so a recursive grep does not
// allocate a full chunk buffer for every small file. The search and the probe
// share it deliberately: they must classify exactly the same bytes, or the
// capped and uncapped runs would disagree on which files were skipped.
func grepHeadSize(size int64) int {
	n := int(size)
	if n < 1 {
		n = 1
	}
	if n > grepChunkSize {
		n = grepChunkSize
	}
	return n
}

// classifyHead returns the skip reason implied by a file's first chunk, or ""
// when the head is ordinary text. The order mirrors grepStreamOpts and matters:
// UTF-16 text is full of NULs, so the BOM check has to come first.
func classifyHead(chunk []byte) string {
	if hasUTF16BOM(chunk) {
		return proto.GrepSkipUndecodable
	}
	if looksBinary(chunk) {
		return proto.GrepSkipBinary
	}
	return ""
}

// probeFile records the skip reason of a file the pool will not search because
// the hit budget is spent. It reads the head only, so a capped run still lists
// what it never searched — at one chunk per file instead of a full search.
// A file that passes the head checks stays out of the skipped list, exactly as
// it would have in the serial path once its hits were dropped by the cap.
func probeFile(j *grepJob, opts grepFileOpts) {
	size, reason, ok := grepFileHead(j.file, j.size, opts)
	if !ok {
		j.reason = reason
		return
	}
	f, err := os.Open(j.file)
	if err != nil {
		return // unreadable: skipped quietly, as the serial path did
	}
	defer f.Close()
	var buf []byte
	if sc := opts.scratch; sc != nil {
		sc.read = sizedBuffer(sc.read, grepHeadSize(size))
		buf = sc.read
	} else {
		buf = make([]byte, grepHeadSize(size))
	}
	n, _ := f.Read(buf)
	if n <= 0 {
		return
	}
	j.reason = classifyHead(buf[:n])
}

// searchFile stats, filters and searches one file, recording either its hits
// or the reason it was skipped.
func searchFile(j *grepJob, m *lineMatcher, max int, opts grepFileOpts) {
	size, reason, ok := grepFileHead(j.file, j.size, opts)
	if !ok {
		j.reason = reason
		return
	}
	f, err := os.Open(j.file)
	if err != nil {
		return // unreadable: skipped quietly, as the serial path did
	}
	defer f.Close()
	lines, truncated, err := grepStreamOpts(f, m, max, grepOptions{noGBK: opts.noGBK, bufSize: grepHeadSize(size), scratch: opts.scratch})
	switch err {
	case nil:
	case errBinary:
		j.reason = proto.GrepSkipBinary
		return
	case errNotText:
		j.reason = proto.GrepSkipUndecodable
		return
	default:
		return
	}
	j.truncated = truncated
	for _, l := range lines {
		j.hits = append(j.hits, proto.GrepHit{
			File:      j.file,
			Line:      l.No,
			Text:      l.Text,
			Encoding:  l.Encoding,
			TextError: l.TextError,
		})
	}
}

// mergeGrepJobs flattens the per-file outcomes in walk order and enforces the
// global cap. It is separate from the handler so the cap, the truncation flag
// and the skip accounting can be tested without an HTTP round trip — and so
// the cap is applied in one place even though the searching is parallel.
func mergeGrepJobs(jobs []grepJob, max int) proto.GrepResponse {
	// Size the output slices from what the pool actually produced. Both stay
	// nil when empty, so the JSON a caller sees is unchanged (null, not []).
	total, skipped := 0, 0
	for _, j := range jobs {
		if j.reason != "" {
			skipped++
			continue
		}
		total += len(j.hits)
	}
	var resp proto.GrepResponse
	if n := min(total, max); n > 0 {
		resp.Hits = make([]proto.GrepHit, 0, n)
	}
	if n := min(skipped, grepMaxSkipped); n > 0 {
		resp.Skipped = make([]proto.GrepSkip, 0, n)
	}
	for _, j := range jobs {
		if j.reason != "" {
			resp.SkippedCount++
			if len(resp.Skipped) < grepMaxSkipped {
				resp.Skipped = append(resp.Skipped, proto.GrepSkip{File: j.file, Reason: j.reason})
			}
			continue
		}
		if j.truncated {
			resp.Truncated = true
		}
		for _, h := range j.hits {
			if len(resp.Hits) >= max {
				resp.Truncated = true
				break
			}
			resp.Hits = append(resp.Hits, h)
		}
	}
	return resp
}
