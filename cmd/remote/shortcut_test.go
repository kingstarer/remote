package main

import (
	"strings"
	"testing"
)

// A .cmd wrapper cannot carry `| & < > ^` when PowerShell invokes it: PowerShell
// builds a command line for cmd.exe without escaping for cmd, and cmd re-parses
// it *before* the batch file runs — `remotework grep 'A|B'` had cmd execute `B` as
// a command, and `A>B` created a file named B. A .ps1 wrapper is what PowerShell
// picks when both exist, and it forwards argv natively.
func TestPowerShellWrapperForwardsArgvNatively(t *testing.T) {
	_, ps1, _ := wrapperScripts(`C:\bin\remote.exe`, "work", "")

	if !strings.Contains(ps1, "@args") {
		t.Errorf("the ps1 wrapper must splat the real argv:\n%s", ps1)
	}
	if strings.Contains(ps1, "%*") {
		t.Errorf("%%* is the batch re-parsing that this wrapper exists to avoid:\n%s", ps1)
	}
	if !strings.Contains(ps1, "--server work") {
		t.Errorf("wrapper must pin the machine:\n%s", ps1)
	}
	if !strings.Contains(ps1, "$LASTEXITCODE") {
		t.Errorf("wrapper must propagate the exit code:\n%s", ps1)
	}
}

// bash was already correct and must stay that way; cmd keeps %* because it is
// still right for someone typing in cmd.exe with quotes — the defect was
// PowerShell routing through it, which the .ps1 now prevents.
func TestBashAndCmdWrappersKeepTheirOwnForwarding(t *testing.T) {
	sh, _, cm := wrapperScripts(`C:\bin\remote.exe`, "work", "")
	if !strings.Contains(sh, `"$@"`) {
		t.Errorf("bash wrapper must use \"$@\":\n%s", sh)
	}
	if !strings.Contains(cm, "%*") {
		t.Errorf("cmd wrapper still forwards with %%*:\n%s", cm)
	}
}

// The base dir must not leak into the caller's session. cmd gets setlocal; a
// .ps1 runs in the caller's own process, so it has to save and restore.
func TestPowerShellWrapperRestoresTheEnvironment(t *testing.T) {
	_, ps1, _ := wrapperScripts(`C:\bin\remote.exe`, "work", `D:\code\myproject`)

	if !strings.Contains(ps1, `$env:REMOTE_CWD = 'D:\code\myproject'`) {
		t.Errorf("base dir not baked in:\n%s", ps1)
	}
	if !strings.Contains(ps1, "finally") {
		t.Errorf("must restore REMOTE_CWD even when the command fails:\n%s", ps1)
	}

	_, bare, _ := wrapperScripts(`C:\bin\remote.exe`, "work", "")
	if strings.Contains(bare, "REMOTE_CWD") {
		t.Errorf("no --cwd means no env line at all:\n%s", bare)
	}
}

// A path with a quote in it must not break out of the PowerShell literal.
func TestPowerShellWrapperEscapesQuotes(t *testing.T) {
	_, ps1, _ := wrapperScripts(`C:\it's\remote.exe`, "work", `D:\it's\proj`)
	if !strings.Contains(ps1, `'C:\it''s\remote.exe'`) {
		t.Errorf("exe path quote not doubled:\n%s", ps1)
	}
	if !strings.Contains(ps1, `'D:\it''s\proj'`) {
		t.Errorf("cwd quote not doubled:\n%s", ps1)
	}
}

// The name becomes a file name, so it has to be checked before it is used to
// build one — otherwise `server shortcut ../evil` writes outside --dir.
func TestValidServerName(t *testing.T) {
	for _, ok := range []string{"work", "client-b", "lab_1", "a.b"} {
		if err := validServerName(ok); err != nil {
			t.Errorf("%q should be accepted: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "..", ".", "a/b", `a\b`, "a b", "a*b", "a:b"} {
		if err := validServerName(bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}
