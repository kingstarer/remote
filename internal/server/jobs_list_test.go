package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"remote/internal/proto"
)

func newJobsTestServer(t *testing.T) *Server {
	t.Helper()
	s := testServer(t)
	s.jobs = newJobStore(s)
	s.runs = newRunRegistry()
	return s
}

func findJob(resp proto.JobsResponse, id string) *proto.JobInfo {
	for i := range resp.Jobs {
		if resp.Jobs[i].Id == id {
			return &resp.Jobs[i]
		}
	}
	return nil
}

// An agent that lost track of an async job (its context was cut, it forgot the
// id) must be able to find it again: what runs, since when, from which machine.
func TestJobsListShowsAsyncJobs(t *testing.T) {
	s := newJobsTestServer(t)
	before := time.Now().Add(-time.Second)
	id := s.jobs.start(proto.RunRequest{Cmd: "Start-Sleep 30\nWrite-Output done", Cwd: t.TempDir(), TimeoutMs: 120_000},
		jobOwner{token: "tokA", client: "clienta"})
	t.Cleanup(func() { s.killJob(id) })

	got := findJob(s.listJobs("tokA", false, time.Now()), id)
	if got == nil {
		t.Fatal("a running async job is not listed")
	}
	started, err := time.Parse(time.RFC3339, got.StartedAt)
	if got.Kind != proto.JobKindAsync || got.Status != proto.JobRunning || got.Client != "clienta" || !got.Mine ||
		!strings.HasPrefix(got.Cmd, "Start-Sleep 30") || got.TimeoutMs != 120_000 || err != nil || started.Before(before.Truncate(time.Second)) {
		t.Errorf("listed as %+v", got)
	}
	if other := findJob(s.listJobs("tokB", false, time.Now()), id); other == nil || other.Mine {
		t.Errorf("another session sees %+v, want it listed and not marked mine", other)
	}

	if _, ok := s.killJob(id); !ok {
		t.Fatal("killJob did not find the job")
	}
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		// kill marks the job at once; EndedAt appears when the process has exited.
		if j := findJob(s.listJobs("tokA", true, time.Now()), id); j != nil && j.EndedAt != "" {
			if j.Status != proto.JobKilled {
				t.Errorf("after kill: %+v", j)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("killed job still running after 15s")
		}
	}
	if findJob(s.listJobs("tokA", false, time.Now()), id) != nil {
		t.Error("a finished job is listed without --all")
	}
}

// A synchronous run whose client has gone (the caller's own tool timed out, the
// network dropped) keeps running on the host until its server-side timeout,
// with nobody left to receive its output. Listing it is the only way to know it
// is still there, and jobkill the only way to stop it early.
func TestJobsListShowsAndKillsSyncRun(t *testing.T) {
	s := newJobsTestServer(t)
	done := make(chan proto.RunResponse, 1)
	go func() {
		resp, _ := s.runSync(context.Background(), proto.RunRequest{Cmd: "Start-Sleep 60", Cwd: t.TempDir(), TimeoutMs: 90_000},
			jobOwner{token: "tokA", client: "clienta"})
		done <- resp
	}()

	var id string
	for deadline := time.Now().Add(20 * time.Second); id == "" && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		for _, j := range s.listJobs("tokB", false, time.Now()).Jobs {
			if j.Kind == proto.JobKindSync {
				id = j.Id
				if j.Status != proto.JobRunning || j.Client != "clienta" || j.Mine || j.TimeoutMs != 90_000 || j.Cmd != "Start-Sleep 60" {
					t.Errorf("sync run listed as %+v", j)
				}
			}
		}
	}
	if id == "" {
		t.Fatal("a running sync run is not listed")
	}
	killedAt := time.Now()
	if _, ok := s.killJob(id); !ok {
		t.Fatal("killJob does not know the sync run")
	}
	select {
	case resp := <-done:
		if !resp.Killed || resp.TimedOut {
			t.Errorf("run response after jobkill: %+v", resp)
		}
		if waited := time.Since(killedAt); waited > 15*time.Second {
			t.Errorf("jobkill took %v to stop the run", waited)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("jobkill did not stop the sync run")
	}
	if findJob(s.listJobs("tokA", true, time.Now()), id) != nil {
		t.Error("a sync run whose response was delivered is still listed")
	}
}

func TestCmdPreview(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"Start-Sleep 30", "Start-Sleep 30"},
		{"\r\n\n  go test ./...  \r\nWrite-Output done\n", "go test ./... …(+1 lines)"},
		{strings.Repeat("中", 100), strings.Repeat("中", 80) + "…"},
	} {
		if got := cmdPreview(c.in); got != c.want {
			t.Errorf("cmdPreview(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
