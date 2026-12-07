package server

import (
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"remote/internal/proto"
)

// jobChunkCap bounds how many bytes of a stream one poll returns.
const jobChunkCap = 1 << 20

type job struct {
	id        string
	dir       string
	cmd, cwd  string
	who       jobOwner
	timeoutMs int64
	startedAt time.Time
	endedAt   time.Time
	mu        sync.Mutex
	status    string
	exitCode  int
	proc      *os.Process
	outPath   string
	errPath   string
}

type jobStore struct {
	s    *Server
	mu   sync.Mutex
	jobs map[string]*job
	// sweptAt is when the retention sweep last ran, so the upkeep ticker can
	// call maybeSweep on every beat without walking the job directory each time.
	sweptAt time.Time
}

// Job retention. A finished job keeps both a store entry (which is what makes
// it pollable) and a directory holding its script and the two stream logs; a
// week is long enough to read back a run from the weekend, short enough that a
// daemon up for months does not accumulate unbounded output.
const jobRecordTTL = 7 * 24 * time.Hour

// jobSweepInterval throttles that sweep. The upkeep ticker beats every few
// seconds and walking the job directory that often would stat every job for
// nothing, so the work happens at most once an hour.
const jobSweepInterval = time.Hour

func newJobStore(s *Server) *jobStore {
	return &jobStore{s: s, jobs: map[string]*job{}}
}

// maybeSweep runs the retention sweep at most once per jobSweepInterval.
func (js *jobStore) maybeSweep(now time.Time) {
	js.mu.Lock()
	if now.Sub(js.sweptAt) < jobSweepInterval {
		js.mu.Unlock()
		return
	}
	js.sweptAt = now
	js.mu.Unlock()
	js.sweep(now)
}

// sweep reclaims finished jobs past jobRecordTTL, on both sides of the record:
// the store entry and the directory on disk. Reclaiming only one of them would
// leave either a pollable job whose output is gone, or output nothing can
// reach.
//
// Directories are judged by their mtime, which is the only age signal for jobs
// started by a previous daemon run — the store is rebuilt empty on boot, so
// those have no entry to consult and would otherwise never be reclaimed. A
// running job is never touched: its directory stops changing the moment the
// script is written, so mtime alone would make a long run look ancient.
func (js *jobStore) sweep(now time.Time) {
	js.mu.Lock()
	pending := make([]*job, 0, len(js.jobs))
	for _, j := range js.jobs {
		pending = append(pending, j)
	}
	js.mu.Unlock()

	// The store lock is not held across expired(), which takes the job's own
	// lock: nesting the two would risk an ordering deadlock against the paths
	// that acquire them in the other order.
	for _, j := range pending {
		if !js.expired(j, now) {
			continue
		}
		js.mu.Lock()
		delete(js.jobs, j.id)
		js.mu.Unlock()
	}

	entries, err := os.ReadDir(js.s.cfg.JobDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil || now.Sub(info.ModTime()) < jobRecordTTL {
			continue
		}
		if j := js.get(e.Name()); j != nil && !js.expired(j, now) {
			continue // still running
		}
		_ = os.RemoveAll(filepath.Join(js.s.cfg.JobDir, e.Name()))
	}
}

// expired reports whether a job is at or past the retention window. A job that
// has not finished yet is never expired, whatever its age.
func (js *jobStore) expired(j *job, now time.Time) bool {
	j.mu.Lock()
	status, ended, started := j.status, j.endedAt, j.startedAt
	j.mu.Unlock()
	if status == proto.JobRunning {
		return false
	}
	since := ended
	if since.IsZero() {
		since = started
	}
	return now.Sub(since) >= jobRecordTTL
}

// start launches an async job: pwsh runs the script with its streams redirected
// to files under the job directory so output survives past the client poll and
// past token expiry. The command keeps running on the host regardless of the
// client's auth state — auth governs who may issue and read, not the lifetime
// of work already started.
func (js *jobStore) start(req proto.RunRequest, who jobOwner) string {
	id := randHex(12)
	dir := filepath.Join(js.s.cfg.JobDir, id)
	_ = os.MkdirAll(dir, 0o700)

	scriptPath := filepath.Join(dir, "script.ps1")
	_ = os.WriteFile(scriptPath, []byte(buildScript(req)), 0o600)

	j := &job{
		id:        id,
		dir:       dir,
		cmd:       req.Cmd,
		cwd:       req.Cwd,
		who:       who,
		timeoutMs: req.TimeoutMs,
		startedAt: time.Now(),
		status:    proto.JobRunning,
		outPath:   filepath.Join(dir, "out.log"),
		errPath:   filepath.Join(dir, "err.log"),
	}

	outF, _ := os.Create(j.outPath)
	errF, _ := os.Create(j.errPath)

	cmd := exec.Command(js.s.pwsh, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", scriptPath)
	cmd.Stdin = nil
	cmd.Stdout = outF
	cmd.Stderr = errF

	if err := cmd.Start(); err != nil {
		_ = outF.Close()
		_ = errF.Close()
		j.mu.Lock()
		j.status = proto.JobDone
		j.exitCode = -1
		j.endedAt = time.Now()
		j.mu.Unlock()
		js.put(j)
		return id
	}
	j.proc = cmd.Process

	timeout := time.Duration(req.TimeoutMs) * time.Millisecond
	go func() {
		var timer *time.Timer
		if timeout > 0 {
			timer = time.AfterFunc(timeout, func() { killTree(cmd.Process.Pid) })
		}
		err := cmd.Wait()
		if timer != nil {
			timer.Stop()
		}
		_ = outF.Close()
		_ = errF.Close()
		j.mu.Lock()
		if j.status != proto.JobKilled {
			j.status = proto.JobDone
		}
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				j.exitCode = ee.ExitCode()
			} else {
				j.exitCode = -1
			}
		}
		j.endedAt = time.Now()
		j.mu.Unlock()
	}()

	js.put(j)
	return id
}

func (js *jobStore) put(j *job) {
	js.mu.Lock()
	js.jobs[j.id] = j
	js.mu.Unlock()
}

// all returns every job the store still holds, running or finished.
func (js *jobStore) all() []*job {
	js.mu.Lock()
	defer js.mu.Unlock()
	out := make([]*job, 0, len(js.jobs))
	for _, j := range js.jobs {
		out = append(out, j)
	}
	return out
}

// info is the job as GET /joblist shows it, plus its start time for ordering.
func (j *job) info(requester string, now time.Time) (proto.JobInfo, time.Time) {
	j.mu.Lock()
	status, exit, started, ended := j.status, j.exitCode, j.startedAt, j.endedAt
	j.mu.Unlock()
	end := now
	if !ended.IsZero() {
		end = ended
	}
	info := proto.JobInfo{
		Id: j.id, Kind: proto.JobKindAsync, Status: status, ExitCode: exit,
		StartedAt: started.Format(time.RFC3339), ElapsedMs: end.Sub(started).Milliseconds(),
		TimeoutMs: j.timeoutMs, Cmd: cmdPreview(j.cmd), Cwd: j.cwd,
		Client: j.who.client, Mine: requester != "" && requester == j.who.token,
	}
	if !ended.IsZero() {
		info.EndedAt = ended.Format(time.RFC3339)
	}
	return info, started
}

func (js *jobStore) get(id string) *job {
	js.mu.Lock()
	defer js.mu.Unlock()
	return js.jobs[id]
}

func (js *jobStore) kill(id string) bool {
	j := js.get(id)
	if j == nil {
		return false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.status == proto.JobRunning && j.proc != nil {
		killTree(j.proc.Pid)
		j.status = proto.JobKilled
	}
	return true
}

// snapshot builds a JobResponse, reading each stream from the given offsets.
func (j *job) snapshot(outOff, errOff int64) proto.JobResponse {
	j.mu.Lock()
	status, exit, started, ended := j.status, j.exitCode, j.startedAt, j.endedAt
	j.mu.Unlock()

	out, outSize, outNext := readFrom(j.outPath, outOff)
	errb, errSize, errNext := readFrom(j.errPath, errOff)

	resp := proto.JobResponse{
		Id:        j.id,
		Status:    status,
		ExitCode:  exit,
		StartedAt: started.Format(time.RFC3339),
		Out:       string(out),
		Err:       string(errb),
		OutNext:   outNext,
		ErrNext:   errNext,
		OutSize:   outSize,
		ErrSize:   errSize,
	}
	if !ended.IsZero() {
		resp.EndedAt = ended.Format(time.RFC3339)
	}
	return resp
}

// readFrom returns up to jobChunkCap bytes of path starting at off, plus the
// total size and the next offset to request.
func readFrom(path string, off int64) ([]byte, int64, int64) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, off
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, 0, off
	}
	size := fi.Size()
	buf, next := readChunk(f, size, off)
	return buf, size, next
}

// readChunk returns up to jobChunkCap bytes at off, plus the offset the next
// poll should ask for.
//
// A single ReadAt is not enough: it may return fewer bytes than requested (the
// file shrank since the stat, or the volume is a network share that closed
// early). The short case must not be papered over by handing back the full-size
// buffer — its tail is still zeroed, and those NULs would be streamed to the
// client as part of the job output. The read is therefore looped until the
// buffer is full, EOF, or no progress; the offset then advances by the bytes
// actually produced, so the next poll resumes exactly where this one stopped
// rather than skipping the gap.
func readChunk(f io.ReaderAt, size, off int64) ([]byte, int64) {
	if off < 0 || off > size {
		off = size
	}
	n := size - off
	if n > jobChunkCap {
		n = jobChunkCap
	}
	if n <= 0 {
		return nil, off
	}
	buf := make([]byte, n)
	got := 0
	for got < len(buf) {
		k, err := f.ReadAt(buf[got:], off+int64(got))
		got += k
		if err != nil || k == 0 {
			break // EOF, or a source that cannot make progress
		}
	}
	return buf[:got], off + int64(got)
}

// registerJobs wires GET /joblist (what is running), GET /jobs/{id} (poll an async
// job or a sync run) and DELETE /jobs/{id} (kill an async job or a running sync
// run). The list has a path of its own rather than GET /jobs: an older remoted
// redirects /jobs to /jobs/, and a signed request that follows a redirect fails
// its signature, so the client could not tell "this server has no list" from a
// rejected login.
func (s *Server) registerJobs(mux *http.ServeMux) {
	mux.HandleFunc("/joblist", s.guard(s.handleJobList))
	mux.HandleFunc("/jobs/", func(w http.ResponseWriter, r *http.Request) {
		body, ok := s.readBody(w, r)
		if !ok {
			return
		}
		if ae := s.authcheck(r, body); ae != nil {
			s.replyAuthErr(w, ae)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/jobs/")
		if id == "" {
			writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "missing job id")
			return
		}
		if r.Method == http.MethodDelete {
			resp, ok := s.killJob(id)
			if !ok {
				writeErr(w, http.StatusNotFound, proto.CodeBadRequest, "no such job")
				return
			}
			s.audit.logf("job KILL src=%s job=%s", clientIP(r), id)
			writeJSON(w, http.StatusOK, resp)
			return
		}
		outOff, _ := strconv.ParseInt(r.URL.Query().Get("outOff"), 10, 64)
		errOff, _ := strconv.ParseInt(r.URL.Query().Get("errOff"), 10, 64)
		snap, ok := s.jobSnapshot(id, outOff, errOff)
		if !ok {
			writeErr(w, http.StatusNotFound, proto.CodeBadRequest, "no such job")
			return
		}
		writeJSON(w, http.StatusOK, snap)
	})
}
