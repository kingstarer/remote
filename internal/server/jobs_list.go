package server

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"remote/internal/proto"
)

// jobOwner is who started a job or sync run: the session (to answer "mine?")
// and the enrolled client name (what a person recognises in a list).
type jobOwner struct {
	token  string
	client string
}

// A sync run that ends after its caller has gone is kept so its output can still
// be fetched with `remote wait <id>`. It is held in memory, up to syncRunCap per
// stream, so both how many are kept and for how long are bounded.
const (
	syncResultKeep = 20
	syncResultTTL  = 24 * time.Hour
)

// syncRun is a synchronous /run. Its output goes back on the request, but the
// request can outlive its client — the caller's own tool gives up, the
// connection drops — and the command then runs on until the server-side timeout
// with nobody waiting for it. So while it runs it is listed (the caller learns
// it is still there and need not start it again), its output can be read by id,
// and jobkill stops it. When it ends, a delivered response leaves nothing
// behind; if the caller had gone, the result stays until read or expired.
type syncRun struct {
	id        string
	cmd, cwd  string
	who       jobOwner
	startedAt time.Time
	timeoutMs int64

	mu       sync.Mutex
	pid      int
	killed   bool
	out, err *capBuffer // set once the process has started
	endedAt  time.Time  // zero while running
	exitCode int
	timedOut bool
	orphaned bool // the caller was gone when the run ended
	unread   bool // orphaned, and not yet read to the end
}

// started records the process that runs the script and the buffers its output
// goes to. A kill that arrived before the process existed is carried out now.
func (r *syncRun) started(pid int, out, errb *capBuffer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pid, r.out, r.err = pid, out, errb
	if r.killed {
		killTree(pid)
	}
}

// kill stops the run. One that has already ended is left alone: its PID may
// belong to another process by now.
func (r *syncRun) kill() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.killed || !r.endedAt.IsZero() {
		return
	}
	r.killed = true
	if r.pid != 0 {
		killTree(r.pid)
	}
}

func (r *syncRun) wasKilled() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.killed
}

// finish records how the run ended, and whether its caller was still there to
// receive the response.
func (r *syncRun) finish(res runResult, callerGone bool, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.endedAt, r.exitCode, r.timedOut = now, res.exitCode, res.timedOut
	if r.killed {
		r.exitCode, r.timedOut = -1, false
	}
	r.orphaned, r.unread = callerGone, callerGone
}

func (r *syncRun) status() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.statusLocked()
}

func (r *syncRun) statusLocked() string {
	switch {
	case r.killed:
		return proto.JobKilled
	case r.endedAt.IsZero():
		return proto.JobRunning
	}
	return proto.JobDone
}

func (r *syncRun) keep() (orphaned bool, ended time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.orphaned, r.endedAt
}

func (r *syncRun) info(requester string, now time.Time) proto.JobInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	end := now
	if !r.endedAt.IsZero() {
		end = r.endedAt
	}
	info := proto.JobInfo{
		Id: r.id, Kind: proto.JobKindSync, Status: r.statusLocked(), ExitCode: r.exitCode,
		StartedAt: r.startedAt.Format(time.RFC3339), ElapsedMs: end.Sub(r.startedAt).Milliseconds(),
		TimeoutMs: r.timeoutMs, Cmd: cmdPreview(r.cmd), Cwd: r.cwd,
		Client: r.who.client, Mine: requester != "" && requester == r.who.token,
		Unread: r.unread,
	}
	if !r.endedAt.IsZero() {
		info.EndedAt = r.endedAt.Format(time.RFC3339)
	}
	return info
}

// snapshot reads the run the way an async job is read: each stream from the
// offset given. Reading a finished run to the end of both streams marks it read.
func (r *syncRun) snapshot(outOff, errOff int64) proto.JobResponse {
	r.mu.Lock()
	defer r.mu.Unlock()
	resp := proto.JobResponse{
		Id: r.id, Status: r.statusLocked(), ExitCode: r.exitCode,
		StartedAt: r.startedAt.Format(time.RFC3339), TimedOut: r.timedOut,
		OutNext: outOff, ErrNext: errOff,
	}
	if r.out != nil {
		var out, errb []byte
		out, resp.OutSize, resp.OutNext = r.out.chunk(outOff)
		errb, resp.ErrSize, resp.ErrNext = r.err.chunk(errOff)
		resp.Out, resp.Err = string(out), string(errb)
		resp.Truncated = r.out.isTruncated() || r.err.isTruncated()
	}
	if !r.endedAt.IsZero() {
		resp.EndedAt = r.endedAt.Format(time.RFC3339)
		if resp.OutNext == resp.OutSize && resp.ErrNext == resp.ErrSize {
			r.unread = false
		}
	}
	return resp
}

// runRegistry holds the sync runs currently executing and the results kept for
// callers that left. A nil registry (a Server assembled piecemeal in a test)
// records nothing.
type runRegistry struct {
	mu   sync.Mutex
	runs map[string]*syncRun
}

func newRunRegistry() *runRegistry {
	return &runRegistry{runs: map[string]*syncRun{}}
}

func (rr *runRegistry) begin(req proto.RunRequest, timeout time.Duration, who jobOwner) *syncRun {
	r := &syncRun{
		id: randHex(12), cmd: req.Cmd, cwd: req.Cwd, who: who,
		startedAt: time.Now(), timeoutMs: timeout.Milliseconds(),
	}
	if rr != nil {
		rr.mu.Lock()
		rr.runs[r.id] = r
		rr.mu.Unlock()
	}
	return r
}

// end is called once a run is over: it is forgotten unless its caller had gone.
func (rr *runRegistry) end(id string, now time.Time) {
	if rr == nil {
		return
	}
	rr.mu.Lock()
	defer rr.mu.Unlock()
	if r := rr.runs[id]; r != nil {
		if orphaned, _ := r.keep(); !orphaned {
			delete(rr.runs, id)
		}
	}
	rr.pruneLocked(now)
}

// pruneLocked drops kept results older than syncResultTTL, then the oldest
// beyond syncResultKeep. A run still executing is never dropped.
func (rr *runRegistry) pruneLocked(now time.Time) {
	type kept struct {
		id    string
		ended time.Time
	}
	var results []kept
	for id, r := range rr.runs {
		_, ended := r.keep()
		switch {
		case ended.IsZero():
		case now.Sub(ended) >= syncResultTTL:
			delete(rr.runs, id)
		default:
			results = append(results, kept{id, ended})
		}
	}
	if len(results) <= syncResultKeep {
		return
	}
	sort.Slice(results, func(a, b int) bool { return results[a].ended.After(results[b].ended) })
	for _, k := range results[syncResultKeep:] {
		delete(rr.runs, k.id)
	}
}

func (rr *runRegistry) get(id string) *syncRun {
	if rr == nil {
		return nil
	}
	rr.mu.Lock()
	defer rr.mu.Unlock()
	return rr.runs[id]
}

// list returns the runs executing and the results still kept.
func (rr *runRegistry) list(now time.Time) []*syncRun {
	if rr == nil {
		return nil
	}
	rr.mu.Lock()
	defer rr.mu.Unlock()
	rr.pruneLocked(now)
	out := make([]*syncRun, 0, len(rr.runs))
	for _, r := range rr.runs {
		out = append(out, r)
	}
	return out
}

// runSync executes a synchronous /run, listed in s.runs while it runs. ctx is the
// request's: net/http cancels it when the client's connection closes, which is
// how the run knows whether anyone is left to receive its result.
func (s *Server) runSync(ctx context.Context, req proto.RunRequest, who jobOwner) (proto.RunResponse, error) {
	timeout := time.Duration(req.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = time.Duration(s.cfg.DefaultRunMs) * time.Millisecond
	}
	run := s.runs.begin(req, timeout, who)
	res, err := s.execScriptWatched(buildScript(req), timeout, syncRunCap, run.started)
	if err != nil {
		s.runs.end(run.id, time.Now())
		return proto.RunResponse{}, err
	}
	run.finish(res, ctx.Err() != nil, time.Now())
	s.runs.end(run.id, time.Now())
	resp := proto.RunResponse{
		ExitCode:   res.exitCode,
		Stdout:     string(res.stdout),
		Stderr:     string(res.stderr),
		DurationMs: res.durationMs,
		Truncated:  res.truncated,
		TimedOut:   res.timedOut,
	}
	if run.wasKilled() {
		resp.Killed, resp.TimedOut, resp.ExitCode = true, false, -1
	}
	return resp, nil
}

// jobSnapshot reads an async job or a sync run by id, each stream from its offset.
func (s *Server) jobSnapshot(id string, outOff, errOff int64) (proto.JobResponse, bool) {
	if j := s.jobs.get(id); j != nil {
		return j.snapshot(outOff, errOff), true
	}
	if r := s.runs.get(id); r != nil {
		return r.snapshot(outOff, errOff), true
	}
	return proto.JobResponse{}, false
}

// killJob stops an async job or a running sync run by id.
func (s *Server) killJob(id string) (proto.JobResponse, bool) {
	if j := s.jobs.get(id); j != nil {
		s.jobs.kill(id)
		return j.snapshot(0, 0), true
	}
	if r := s.runs.get(id); r != nil {
		r.kill()
		return proto.JobResponse{Id: id, Status: r.status(), StartedAt: r.startedAt.Format(time.RFC3339)}, true
	}
	return proto.JobResponse{}, false
}

// listJobs reports what is running — async jobs and sync runs — together with
// sync results nobody has read yet, newest first. With all it adds the other
// finished jobs, at most proto.JobsListCap of them.
func (s *Server) listJobs(requester string, all bool, now time.Time) proto.JobsResponse {
	type entry struct {
		started time.Time
		info    proto.JobInfo
	}
	var current, finished []entry
	for _, j := range s.jobs.all() {
		info, started := j.info(requester, now)
		if info.Status == proto.JobRunning {
			current = append(current, entry{started, info})
		} else if all {
			finished = append(finished, entry{started, info})
		}
	}
	for _, r := range s.runs.list(now) {
		info := r.info(requester, now)
		if info.EndedAt == "" || info.Unread {
			current = append(current, entry{r.startedAt, info})
		} else if all {
			finished = append(finished, entry{r.startedAt, info})
		}
	}
	newestFirst := func(es []entry) {
		sort.Slice(es, func(a, b int) bool { return es[a].started.After(es[b].started) })
	}
	newestFirst(current)
	newestFirst(finished)
	resp := proto.JobsResponse{Jobs: make([]proto.JobInfo, 0, len(current)+min(len(finished), proto.JobsListCap))}
	for _, e := range current {
		resp.Jobs = append(resp.Jobs, e.info)
	}
	for i, e := range finished {
		if i >= proto.JobsListCap {
			resp.Omitted = len(finished) - proto.JobsListCap
			break
		}
		resp.Jobs = append(resp.Jobs, e.info)
	}
	return resp
}

// handleJobList is GET /joblist[?all=1].
func (s *Server) handleJobList(w http.ResponseWriter, r *http.Request, _ []byte) {
	all := r.URL.Query().Get("all") == "1"
	writeJSON(w, http.StatusOK, s.listJobs(r.Header.Get(proto.HdrToken), all, time.Now()))
}

// cmdPreview is the first non-blank line of a command, trimmed and cut to 80
// runes, noting how many more lines follow: enough to recognise a job in a list
// without pasting a whole script into it.
func cmdPreview(cmd string) string {
	lines := strings.Split(strings.ReplaceAll(cmd, "\r\n", "\n"), "\n")
	first, more := "", 0
	for i, l := range lines {
		if t := strings.TrimSpace(l); t != "" {
			first = t
			for _, m := range lines[i+1:] {
				if strings.TrimSpace(m) != "" {
					more++
				}
			}
			break
		}
	}
	if r := []rune(first); len(r) > 80 {
		first = string(r[:80]) + "…"
	}
	if more > 0 {
		first += fmt.Sprintf(" …(+%d lines)", more)
	}
	return first
}
