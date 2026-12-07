package main

import (
	"strings"
	"testing"
	"time"

	"remote/internal/proto"
)

// --timeout used to go through strconv.Atoi, so "600s" parsed as nothing and the
// run silently fell back to the server's 60-second default.
func TestParseTimeoutSeconds(t *testing.T) {
	for in, want := range map[string]int{"600": 600, "600s": 600, "10m": 600, "1h": 3600, "1.5s": 2, "500ms": 1} {
		if got, err := parseTimeoutSeconds(in); err != nil || got != want {
			t.Errorf("parseTimeoutSeconds(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "abc", "-5", "0", "10x", "-1m"} {
		if got, err := parseTimeoutSeconds(in); err == nil {
			t.Errorf("parseTimeoutSeconds(%q) = %d, want an error", in, got)
		}
	}
}

func TestFormatJobs(t *testing.T) {
	started := time.Date(2026, 9, 14, 20, 31, 5, 0, time.Local)
	lines := formatJobs([]proto.JobInfo{{
		Id: "3f2a9c01", Kind: proto.JobKindAsync, Status: proto.JobRunning,
		StartedAt: started.Format(time.RFC3339), ElapsedMs: (12*time.Minute + 3*time.Second).Milliseconds(),
		Client: "clienta", Mine: true, Cmd: "go test ./internal/server -bench Fold",
	}, {
		Id: "77aa", Kind: proto.JobKindSync, Status: proto.JobRunning,
		StartedAt: started.Format(time.RFC3339), ElapsedMs: 4200, Client: "clientb", Cmd: "Start-Sleep 60",
	}})
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "ID") {
		t.Fatalf("got %q", lines)
	}
	for _, want := range []string{"3f2a9c01", "async", "running", "09-14 20:31:05", "12m03s", "clienta*", "go test ./internal/server -bench Fold"} {
		if !strings.Contains(lines[1], want) {
			t.Errorf("row %q lacks %q", lines[1], want)
		}
	}
	if !strings.Contains(lines[2], "sync") || !strings.Contains(lines[2], "4s") || strings.Contains(lines[2], "clientb*") {
		t.Errorf("sync row %q", lines[2])
	}
}
