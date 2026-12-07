package server

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"remote/internal/proto"
)

// Retention is what stops a long-lived daemon from growing without bound: the
// map entry, the job directory and its logs all have to go, and a job that is
// still running must survive however old its directory looks.

// newJobTTLFixture builds a store over a fresh job directory.
func newJobTTLFixture(t *testing.T) (*jobStore, string) {
	t.Helper()
	dir := t.TempDir()
	js := newJobStore(&Server{cfg: Config{JobDir: dir}})
	return js, dir
}

// plantJob writes the files a real job owns (script plus the two stream logs)
// and registers an entry in the store, so both halves of the record exist.
func plantJob(t *testing.T, js *jobStore, id, status string, ended time.Time) string {
	t.Helper()
	dir := filepath.Join(js.s.cfg.JobDir, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"script.ps1", "out.log", "err.log"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	endedAt := ended
	if status == proto.JobRunning {
		endedAt = time.Time{} // a running job has no end time yet
	}
	js.put(&job{
		id: id, dir: dir,
		startedAt: ended, endedAt: endedAt, status: status,
		outPath: filepath.Join(dir, "out.log"),
		errPath: filepath.Join(dir, "err.log"),
	})
	return dir
}

// ageDir back-dates a directory. The sweep falls back to the directory mtime
// for records it has no entry for — which is every job left behind by a
// previous daemon run, since the store starts empty on boot.
func ageDir(t *testing.T, dir string, d time.Duration) {
	t.Helper()
	when := time.Now().Add(-d)
	if err := os.Chtimes(dir, when, when); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// A finished job past the window must be reclaimed on both sides: leaving the
// map entry would keep a pollable job whose output is gone, and leaving the
// directory would keep the output of a job nothing can reach.
func TestJobSweepReclaimsExpiredJob(t *testing.T) {
	js, _ := newJobTTLFixture(t)
	now := time.Now()
	old := now.Add(-jobRecordTTL - 24*time.Hour)

	dir := plantJob(t, js, "old", proto.JobDone, old)
	ageDir(t, dir, jobRecordTTL+24*time.Hour)
	recent := plantJob(t, js, "recent", proto.JobDone, now.Add(-time.Hour))

	js.sweep(now)

	if js.get("old") != nil {
		t.Error("expired job is still pollable: the map entry survived the sweep")
	}
	if exists(dir) {
		t.Error("expired job directory survived the sweep; its logs are still on disk")
	}
	if js.get("recent") == nil || !exists(recent) {
		t.Error("a job inside the window was reclaimed")
	}
}

// The boundary itself. The window reads "kept for up to jobRecordTTL": one
// second short of it the record is still there, at the mark and past it the
// record is gone. This is what pins retention at exactly 7 days rather than
// "a while".
func TestJobSweepBoundary(t *testing.T) {
	js, _ := newJobTTLFixture(t)
	now := time.Now()

	cases := []struct {
		id   string
		age  time.Duration
		keep bool
	}{
		{"one-second-short", jobRecordTTL - time.Second, true},
		{"exactly-at", jobRecordTTL, false},
		{"one-second-over", jobRecordTTL + time.Second, false},
	}
	for _, c := range cases {
		ageDir(t, plantJob(t, js, c.id, proto.JobDone, now.Add(-c.age)), c.age)
	}

	js.sweep(now)

	for _, c := range cases {
		if got := js.get(c.id) != nil; got != c.keep {
			t.Errorf("%s (age %v): still pollable = %v, want %v", c.id, c.age, got, c.keep)
		}
	}
}

// A running job has no end time, and its directory mtime stops moving as soon
// as the script is in place — a long run therefore looks ancient by mtime
// alone. Reclaiming it would delete the logs of work still in progress.
func TestJobSweepNeverTouchesRunningJob(t *testing.T) {
	js, _ := newJobTTLFixture(t)
	now := time.Now()

	dir := plantJob(t, js, "running", proto.JobRunning, now.Add(-30*24*time.Hour))
	ageDir(t, dir, 30*24*time.Hour) // directory looks a month old

	js.sweep(now)

	if js.get("running") == nil {
		t.Error("running job was dropped from the store")
	}
	if !exists(filepath.Join(dir, "out.log")) {
		t.Error("running job's output was deleted; an in-flight run just lost its log")
	}
}

// A restart rebuilds the map empty, so the directories of a previous run have
// no entry to be judged by. Without the mtime fallback they would never be
// reclaimed — the daemon's disk use would grow with every restart.
func TestJobSweepReclaimsOrphanDirectory(t *testing.T) {
	js, root := newJobTTLFixture(t)
	now := time.Now()

	dir := filepath.Join(root, "orphan")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "out.log"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	ageDir(t, dir, jobRecordTTL+time.Hour)

	fresh := filepath.Join(root, "orphan-fresh")
	if err := os.MkdirAll(fresh, 0o700); err != nil {
		t.Fatal(err)
	}

	js.sweep(now)

	if exists(dir) {
		t.Error("directory left by a previous run was not reclaimed")
	}
	if !exists(fresh) {
		t.Error("a recent directory with no entry was reclaimed")
	}
	if !exists(root) {
		t.Error("the sweep removed the job root itself")
	}
}

// The upkeep ticker fires every few seconds; walking the directory that often
// would stat every job for nothing. Successive calls inside the window must not
// scan — proven by planting an expired job and showing its entry survives.
func TestJobSweepIsThrottled(t *testing.T) {
	js, _ := newJobTTLFixture(t)
	now := time.Now()

	plantJob(t, js, "first", proto.JobDone, now.Add(-jobRecordTTL-time.Hour))
	js.maybeSweep(now)
	if js.get("first") != nil {
		t.Fatal("the first sweep did not run, so the throttle test proves nothing")
	}

	plantJob(t, js, "second", proto.JobDone, now.Add(-jobRecordTTL-time.Hour))
	js.maybeSweep(now) // same instant: inside the interval
	if js.get("second") == nil {
		t.Error("sweep ran again inside the throttle window")
	}

	// Past the interval it must run again.
	js.maybeSweep(now.Add(jobSweepInterval + time.Second))
	if js.get("second") != nil {
		t.Error("sweep did not run once the throttle window had passed")
	}
}
