package main

import (
	"strings"
	"testing"

	"remote/internal/proto"
)

// The line leads with the machine because that is what a person recognises;
// the session id stays because two agents on one machine are separate owners.
func TestLockLineLeadsWithTheMachine(t *testing.T) {
	got := lockLine(proto.LockInfo{
		Path: `D:\code\myproject\AGENTS.md`, Owner: "afaf471d",
		Client: "client-b", SrcIP: "192.0.2.137",
		Hard: true, ExpiresAt: "2026-09-14T15:30:00+08:00", Reason: "tidy up",
	})
	for _, want := range []string{"client=client-b", "(192.0.2.137)", "session=afaf471d", "hard", "reason: tidy up"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	if i, j := strings.Index(got, "client="), strings.Index(got, "session="); i < 0 || j < 0 || i > j {
		t.Errorf("machine should come before the session id:\n%s", got)
	}
}

// A lock the server cannot attribute to a client still has to render.
func TestLockLineFallsBackToTheSession(t *testing.T) {
	got := lockLine(proto.LockInfo{Path: "x", Owner: "afaf471d", ExpiresAt: "t"})
	if !strings.Contains(got, "session=afaf471d") {
		t.Errorf("missing session: %q", got)
	}
	if strings.Contains(got, "client=") {
		t.Errorf("must not render an empty client label: %q", got)
	}
}

// A client entry with no recorded source IP must not render empty parentheses.
func TestLockLineOmitsEmptySourceIP(t *testing.T) {
	got := lockLine(proto.LockInfo{Path: "x", Owner: "o", Client: "client-b", ExpiresAt: "t"})
	if strings.Contains(got, "()") {
		t.Errorf("empty parentheses: %q", got)
	}
	if !strings.Contains(got, "client=client-b") {
		t.Errorf("missing client: %q", got)
	}
}
