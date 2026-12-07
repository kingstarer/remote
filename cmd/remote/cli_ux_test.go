package main

import (
	"strings"
	"testing"

	"remote/internal/client"
	"remote/internal/proto"
)

// lock/renew/checkout parse positionally (a path may look like anything), so
// --reason has to be pulled out by hand. Both spellings must work, and nothing
// else may be swallowed.
func TestPopValueFlag(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		wantVal  string
		wantRest []string
	}{
		{"separate value", []string{"a.txt", "--reason", "tidy up"}, "tidy up", []string{"a.txt"}},
		{"equals form", []string{"a.txt", "--reason=tidy"}, "tidy", []string{"a.txt"}},
		{"absent", []string{"a.txt", "b.txt"}, "", []string{"a.txt", "b.txt"}},
		{"between paths", []string{"a.txt", "--reason", "why", "b.txt"}, "why", []string{"a.txt", "b.txt"}},
		{"trailing flag with no value is left alone", []string{"a.txt", "--reason"}, "", []string{"a.txt", "--reason"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			val, rest := popValueFlag(c.args, "--reason")
			if val != c.wantVal {
				t.Errorf("value = %q, want %q", val, c.wantVal)
			}
			if strings.Join(rest, "|") != strings.Join(c.wantRest, "|") {
				t.Errorf("rest = %v, want %v", rest, c.wantRest)
			}
		})
	}
}

func TestFilterLocks(t *testing.T) {
	in := []proto.LockInfo{
		{Path: `D:\code\myproject\a.txt`, Mine: true},
		{Path: `D:\code\myproject\b.txt`},
	}
	if got := filterLocks(in, true, ""); len(got) != 1 || got[0].Path != `D:\code\myproject\a.txt` {
		t.Errorf("--mine should keep only my lock, got %+v", got)
	}
	if got := filterLocks(in, false, `d:\code\myproject\b.txt`); len(got) != 1 || got[0].Path != `D:\code\myproject\b.txt` {
		t.Errorf("--path should match case-insensitively, got %+v", got)
	}
	if got := filterLocks(in, false, ""); len(got) != 2 {
		t.Errorf("no filters should keep everything, got %d", len(got))
	}
	if got := filterLocks(in, true, `d:\code\myproject\b.txt`); len(got) != 0 {
		t.Errorf("filters combine with AND, got %+v", got)
	}
}

func TestLockLineShowsWhatAnAgentNeedsToDecide(t *testing.T) {
	l := proto.LockInfo{
		Path: `D:\code\myproject\AGENTS.md`, Owner: "a1b2c3d4", Hard: true,
		ExpiresAt: "2026-09-14T15:30:00+08:00", AcquiredAt: "2026-09-14T15:00:00+08:00",
		Reason: "tidy up",
	}
	got := lockLine(l)
	for _, want := range []string{`D:\code\myproject\AGENTS.md`, "a1b2c3d4", "hard", "until 2026-09-14T15:30:00+08:00", "since 2026-09-14T15:00:00+08:00", "reason: tidy up"} {
		if !strings.Contains(got, want) {
			t.Errorf("line is missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "<- mine") {
		t.Error("someone else's lock must not be marked mine")
	}

	l.Mine = true
	if !strings.Contains(lockLine(l), "<- mine") {
		t.Error("my own lock should be marked")
	}

	bare := lockLine(proto.LockInfo{Path: "x", Owner: "o", ExpiresAt: "t"})
	if strings.Contains(bare, "reason:") || strings.Contains(bare, "since") {
		t.Errorf("absent fields must not render as empty labels: %q", bare)
	}
	if !strings.Contains(bare, "soft") {
		t.Errorf("a non-hard lock should read soft: %q", bare)
	}
}

// The base dir is the setting most easily wrong, and it was invisible until it
// appeared in this table.
func TestServerRowShowsTheBaseDir(t *testing.T) {
	row := serverRow("work", client.Server{
		Addr: "192.0.2.95:9135", Hostname: "WINHOST01", Cwd: `D:\code\myproject`,
	}, `C:\Users\me\.remote\servers\95\id.key`, true)

	for _, want := range []string{"work", "192.0.2.95:9135", "WINHOST01", `D:\code\myproject`, "key"} {
		if !strings.Contains(row, want) {
			t.Errorf("row is missing %q:\n%s", want, row)
		}
	}

	none := serverRow("x", client.Server{Addr: "a:1"}, "k", false)
	if !strings.Contains(none, "(none)") {
		t.Errorf("an unset cwd must be visible, not blank: %q", none)
	}
	if !strings.Contains(none, "no key") {
		t.Errorf("a missing identity key must be visible: %q", none)
	}
	if !strings.Contains(serverHeader(), "CWD") {
		t.Errorf("header must label the column: %q", serverHeader())
	}
}
