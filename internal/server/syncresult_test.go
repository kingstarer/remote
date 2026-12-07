package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"remote/internal/proto"
)

// waitForSyncRun returns the id of the first sync run the list shows.
func waitForSyncRun(t *testing.T, s *Server) string {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		for _, j := range s.listJobs("", false, time.Now()).Jobs {
			if j.Kind == proto.JobKindSync {
				return j.Id
			}
		}
	}
	t.Fatal("no sync run listed")
	return ""
}

// A caller that loses its connection (its own tool timed out) must not lose the
// run's output with it: the output can be read while the run goes on, and the
// result stays behind once it ends, flagged until someone reads it.
func TestSyncRunOutputSurvivesItsCaller(t *testing.T) {
	s := newJobsTestServer(t)
	ctx, hangUp := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = s.runSync(ctx, proto.RunRequest{
			Cmd: `Write-Output "first"; Start-Sleep 3; Write-Output "second"; [Console]::Error.WriteLine("oops"); exit 7`,
			Cwd: t.TempDir(), TimeoutMs: 60_000,
		}, jobOwner{token: "tokA", client: "clienta"})
	}()
	id := waitForSyncRun(t, s)

	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		snap, ok := s.jobSnapshot(id, 0, 0)
		if !ok {
			t.Fatal("a running sync run cannot be read by id")
		}
		if strings.Contains(snap.Out, "first") {
			if snap.Status != proto.JobRunning || strings.Contains(snap.Out, "second") {
				t.Errorf("mid-run read: %+v", snap)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("output never showed up while the run was going: %+v", snap)
		}
	}

	hangUp()
	<-done

	info := findJob(s.listJobs("tokA", false, time.Now()), id)
	if info == nil || info.Status != proto.JobDone || info.ExitCode != 7 || !info.Unread || !info.Mine || info.EndedAt == "" {
		t.Fatalf("a run that ended after its caller left is listed as %+v, want done(7), unread, without --all", info)
	}
	snap, ok := s.jobSnapshot(id, 0, 0)
	if !ok || snap.Status != proto.JobDone || snap.ExitCode != 7 || snap.EndedAt == "" || snap.TimedOut ||
		!strings.Contains(snap.Out, "first") || !strings.Contains(snap.Out, "second") || !strings.Contains(snap.Err, "oops") ||
		snap.OutNext != snap.OutSize || snap.ErrNext != snap.ErrSize {
		t.Fatalf("result read after the caller left: %+v", snap)
	}
	if findJob(s.listJobs("tokA", false, time.Now()), id) != nil {
		t.Error("a result that has been read is still listed without --all")
	}
	if j := findJob(s.listJobs("tokA", true, time.Now()), id); j == nil || j.Unread {
		t.Errorf("--all shows the read result as %+v", j)
	}
	// The process is gone and its PID may already be someone else's.
	if resp, ok := s.killJob(id); !ok || resp.Status != proto.JobDone {
		t.Errorf("jobkill on a finished run: %+v, %v", resp, ok)
	}
}

// A caller that got its response has the output already; nothing is kept.
func TestSyncRunWithItsCallerLeavesNoRecord(t *testing.T) {
	s := newJobsTestServer(t)
	resp, err := s.runSync(context.Background(), proto.RunRequest{Cmd: `Write-Output hi`, Cwd: t.TempDir(), TimeoutMs: 60_000},
		jobOwner{token: "tokA", client: "clienta"})
	if err != nil || !strings.Contains(resp.Stdout, "hi") {
		t.Fatalf("run: %+v, %v", resp, err)
	}
	if jobs := s.listJobs("tokA", true, time.Now()).Jobs; len(jobs) != 0 {
		t.Errorf("a delivered run left %+v behind", jobs)
	}
}

// Kept results are held in memory, so both how many and how long are bounded;
// runs still executing are never dropped.
func TestSyncResultRetentionIsBounded(t *testing.T) {
	rr := newRunRegistry()
	now := time.Now()
	running := rr.begin(proto.RunRequest{Cmd: "still going"}, time.Hour, jobOwner{})
	var ids []string
	for i := 0; i < syncResultKeep+3; i++ {
		at := now.Add(time.Duration(i) * time.Second)
		r := rr.begin(proto.RunRequest{Cmd: "x"}, time.Minute, jobOwner{})
		r.finish(runResult{}, true, at)
		rr.end(r.id, at)
		ids = append(ids, r.id)
	}
	later := now.Add(time.Minute)
	if n := len(rr.list(later)); n != syncResultKeep+1 {
		t.Fatalf("kept %d runs, want %d results plus the running one", n, syncResultKeep)
	}
	if rr.get(ids[0]) != nil || rr.get(ids[len(ids)-1]) == nil || rr.get(running.id) == nil {
		t.Error("the cap should drop the oldest results and keep the newest and the running run")
	}
	if left := rr.list(now.Add(syncResultTTL + time.Hour)); len(left) != 1 || left[0].id != running.id {
		t.Errorf("after the TTL %d runs are left, want only the running one", len(left))
	}
}
