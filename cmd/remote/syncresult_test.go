package main

import (
	"errors"
	"io"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"

	"remote/internal/client"
	"remote/internal/proto"
)

// A sync run that ended after its caller left is waiting to be read; the list
// has to say so, or an agent that sees nothing running starts it again.
func TestFormatJobsMarksUnreadResults(t *testing.T) {
	lines := formatJobs([]proto.JobInfo{{
		Id: "9bd1", Kind: proto.JobKindSync, Status: proto.JobDone, ExitCode: 0, Unread: true,
		StartedAt: time.Now().Format(time.RFC3339), ElapsedMs: 900_000, Client: "clienta", Cmd: "go test ./...",
	}})
	if len(lines) != 2 || !strings.Contains(lines[1], "done(0),unread") {
		t.Errorf("got %q", lines)
	}
}

func TestJobTrailer(t *testing.T) {
	cases := []struct {
		j    proto.JobResponse
		want []string
	}{
		{proto.JobResponse{Status: proto.JobDone}, nil},
		{proto.JobResponse{Status: proto.JobKilled}, []string{"[job killed]"}},
		{proto.JobResponse{Status: proto.JobDone, TimedOut: true, Truncated: true}, []string{"truncated", "timed out"}},
	}
	for _, c := range cases {
		got := strings.Join(jobTrailer(c.j), "\n")
		if (len(c.want) == 0) != (got == "") {
			t.Errorf("jobTrailer(%+v) = %q, want %q", c.j, got, c.want)
		}
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("jobTrailer(%+v) = %q, lacks %q", c.j, got, w)
			}
		}
	}
}

// When a sync run's connection breaks after the request went out, the command
// goes on running on the server, and the error should say where to find it.
// Not when the connection never opened, and not for async or auth errors.
func TestRunErrorHint(t *testing.T) {
	broken := &url.Error{Op: "Post", URL: "http://x/run", Err: io.ErrUnexpectedEOF}
	refused := &url.Error{Op: "Post", URL: "http://x/run", Err: &net.OpError{Op: "dial", Err: errors.New("refused")}}
	if got := runErrorHint(broken, false); !strings.Contains(got.Error(), "remote wait") || !errors.Is(got, io.ErrUnexpectedEOF) {
		t.Errorf("broken connection: %v", got)
	}
	for name, got := range map[string]error{
		"refused": runErrorHint(refused, false),
		"async":   runErrorHint(broken, true),
		"auth":    runErrorHint(client.ErrTokenExpired, false),
	} {
		if strings.Contains(got.Error(), "remote wait") {
			t.Errorf("%s: unexpected hint in %v", name, got)
		}
	}
}
