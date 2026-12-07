package main

import (
	"strings"
	"testing"
)

// --max-hits was documented and honoured by the server but never registered by
// the client: before the pattern it failed as an unknown flag, after the path it
// was taken as a stray positional argument and silently ignored.
func TestGrepRequestMaxHitsInAnyPosition(t *testing.T) {
	t.Setenv("REMOTE_CWD", `D:\code\myproject`)
	for _, args := range [][]string{
		{"--max-hits", "2", "中文", "AGENTS.md"},
		{"中文", "--max-hits", "2", "AGENTS.md"},
		{"中文", "AGENTS.md", "--max-hits", "2"},
		{"中文", "AGENTS.md", "--max-hits=2"},
	} {
		req, err := grepRequest(args)
		if err != nil {
			t.Fatalf("%q: %v", args, err)
		}
		if req.MaxHits != 2 || req.Pattern != "中文" || req.Path != `D:\code\myproject\AGENTS.md` {
			t.Errorf("%q: got %+v", args, req)
		}
	}
	if req, err := grepRequest([]string{"中文", "AGENTS.md"}); err != nil || req.MaxHits != 0 {
		t.Errorf("without --max-hits the server default applies: %+v %v", req, err)
	}
}

func TestGrepRequestRejectsWhatTheServerWouldIgnore(t *testing.T) {
	t.Setenv("REMOTE_CWD", `D:\code\myproject`)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--max-hits", "0", "x", "AGENTS.md"}, "max-hits"},
		{[]string{"--max-hits", "1001", "x", "AGENTS.md"}, "max-hits"},
		// A second path used to be dropped without a word, so the search quietly
		// covered only the first one.
		{[]string{"x", "cmd", "internal"}, "unexpected argument"},
	} {
		if _, err := grepRequest(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: err = %v, want one mentioning %q", tc.args, err, tc.want)
		}
	}
	// A pattern that starts with "-" still works after "--".
	if req, err := grepRequest([]string{"--", "-D", "AGENTS.md"}); err != nil || req.Pattern != "-D" {
		t.Errorf("-- -D: %+v %v", req, err)
	}
}
