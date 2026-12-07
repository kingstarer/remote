package main

import (
	"strings"
	"testing"
)

// A short path must never reach the daemon: it would resolve it against its own
// process cwd, which is System32 under the logon task but the source tree after
// a deploy.ps1 restart — the same command silently meaning different files.
func TestRpathExpandsAgainstBase(t *testing.T) {
	t.Setenv("REMOTE_CWD", `D:\code\myproject`)
	cases := []struct{ in, want string }{
		{"go.mod", `D:\code\myproject\go.mod`},
		{`src\a.go`, `D:\code\myproject\src\a.go`},
		{"src/a.go", `D:\code\myproject\src\a.go`},
		{".", `D:\code\myproject`},
		{`.\go.mod`, `D:\code\myproject\go.mod`},
		{`\go.mod`, `D:\code\myproject\go.mod`},
		{`D:\other\go.mod`, `D:\other\go.mod`},
		{"d:/other/go.mod", "d:/other/go.mod"},
		{`\\nas\share\f`, `\\nas\share\f`},
	}
	for _, c := range cases {
		got, err := rpath(c.in)
		if err != nil {
			t.Fatalf("rpath(%q): %v", c.in, err)
		}
		if got != c.want {
			t.Errorf("rpath(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// A trailing separator on the base must not double up.
func TestRpathBaseTrailingSeparator(t *testing.T) {
	t.Setenv("REMOTE_CWD", `D:\code\myproject\`)
	got, err := rpath("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	if got != `D:\code\myproject\go.mod` {
		t.Errorf("got %q", got)
	}
}

// With no base dir configured, refuse rather than let the daemon guess.
func TestRpathShortPathWithoutBaseIsAnError(t *testing.T) {
	t.Setenv("REMOTE_CWD", "")
	selectedServer = "" // no profile selected => no profile cwd either
	if _, err := rpath("go.mod"); err == nil {
		t.Fatal("expected an error for a short path with no base dir")
	} else if !strings.Contains(err.Error(), "base dir") {
		t.Errorf("error should say what to set, got: %v", err)
	}
	// An absolute path still works with no base dir at all.
	if got, err := rpath(`D:\x\y`); err != nil || got != `D:\x\y` {
		t.Errorf("absolute path should pass through: %q %v", got, err)
	}
}

func TestIsAbsRemote(t *testing.T) {
	abs := []string{`C:\`, `d:/x`, `\\srv\share`, "//srv/share"}
	rel := []string{"go.mod", `src\a.go`, ".", "", "C:", `:\x`, `1:\x`}
	for _, p := range abs {
		if !isAbsRemote(p) {
			t.Errorf("%q should be absolute", p)
		}
	}
	for _, p := range rel {
		if isAbsRemote(p) {
			t.Errorf("%q should not be absolute", p)
		}
	}
}
