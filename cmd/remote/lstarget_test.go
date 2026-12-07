package main

import (
	"strings"
	"testing"
)

// `remote ls` with no path lists the base dir: it is the directory every short
// path in the profile already resolves against, so asking "what is in there?"
// should not require repeating it.
func TestLsTargetDefaultsToBaseDir(t *testing.T) {
	t.Setenv("REMOTE_CWD", `D:\code\myproject`)

	got, err := lsTarget(nil)
	if err != nil {
		t.Fatalf("bare ls: %v", err)
	}
	if got != `D:\code\myproject` {
		t.Errorf("got %q, want the base dir", got)
	}

	// An explicit "." must mean the same thing.
	if dot, err := lsTarget([]string{"."}); err != nil || dot != got {
		t.Errorf(`ls . = %q (%v), want %q`, dot, err, got)
	}
}

// An argument still wins, short or absolute.
func TestLsTargetUsesTheGivenPath(t *testing.T) {
	t.Setenv("REMOTE_CWD", `D:\code\myproject`)

	if got, err := lsTarget([]string{"subdir"}); err != nil || got != `D:\code\myproject\subdir` {
		t.Errorf("short path: got %q (%v)", got, err)
	}
	if got, err := lsTarget([]string{`D:\other`}); err != nil || got != `D:\other` {
		t.Errorf("absolute path: got %q (%v)", got, err)
	}
}

// With no base dir there is nothing to list, and the error must not blame a "."
// the user never typed.
func TestLsTargetWithoutBaseDirExplainsItself(t *testing.T) {
	t.Setenv("REMOTE_CWD", "")
	selectedServer = ""

	_, err := lsTarget(nil)
	if err == nil {
		t.Fatal("expected an error when there is no base dir")
	}
	msg := err.Error()
	if !strings.Contains(msg, "base dir") || !strings.Contains(msg, "--cwd") {
		t.Errorf("error should say what is missing and how to set it: %q", msg)
	}
	if strings.Contains(msg, `"."`) {
		t.Errorf("error should not quote a path the user never typed: %q", msg)
	}
}
