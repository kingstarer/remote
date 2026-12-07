package server

import (
	"strings"
	"testing"

	"remote/internal/proto"
)

const cdSync = "[Environment]::CurrentDirectory = $PWD.ProviderPath"

// Set-Location moves only PowerShell's own location; the process-wide .NET
// current directory stays wherever the daemon was started. Leaving them out of
// sync means `Get-Content a.txt` and `[IO.File]::ReadAllBytes('a.txt')` in the
// same script resolve to different files.
func TestBuildScriptPinsDotNetCurrentDirectoryToCwd(t *testing.T) {
	s := buildScript(proto.RunRequest{Cmd: "whoami", Cwd: `D:\code\myproject`})

	setLoc := strings.Index(s, "Set-Location -LiteralPath 'D:\\code\\myproject'")
	sync := strings.Index(s, cdSync)
	cmd := strings.Index(s, "whoami")

	if setLoc < 0 {
		t.Fatalf("script should Set-Location to the requested cwd:\n%s", s)
	}
	if sync < 0 {
		t.Fatalf("script should pin [Environment]::CurrentDirectory:\n%s", s)
	}
	if !(setLoc < sync && sync < cmd) {
		t.Errorf("order must be Set-Location -> CurrentDirectory -> command, got %d/%d/%d", setLoc, sync, cmd)
	}
}

// The invariant is "both notions of cwd always agree", not "agree only when a
// cwd was requested" — the daemon's own process directory can drift too.
func TestBuildScriptPinsCurrentDirectoryEvenWithoutCwd(t *testing.T) {
	s := buildScript(proto.RunRequest{Cmd: "whoami"})
	if !strings.Contains(s, cdSync) {
		t.Errorf("script without --cwd should still pin CurrentDirectory:\n%s", s)
	}
	if strings.Contains(s, "Set-Location") {
		t.Errorf("script without --cwd should not Set-Location:\n%s", s)
	}
}

// --json wraps the command; the pin must still land before it.
func TestBuildScriptPinsCurrentDirectoryBeforeJSONCommand(t *testing.T) {
	s := buildScript(proto.RunRequest{Cmd: "Get-Date", Cwd: `C:\tmp`, Format: "json"})
	sync := strings.Index(s, cdSync)
	cmd := strings.Index(s, "(Get-Date) | ConvertTo-Json")
	if sync < 0 || cmd < 0 {
		t.Fatalf("missing pin or json command:\n%s", s)
	}
	if sync > cmd {
		t.Errorf("pin must precede the json-wrapped command")
	}
}

// A path containing a single quote must not be able to break out of the
// Set-Location literal — the pin uses $PWD, so it inherits that safety.
func TestBuildScriptEscapesQuotesInCwd(t *testing.T) {
	s := buildScript(proto.RunRequest{Cmd: "x", Cwd: `C:\it's\here`})
	if !strings.Contains(s, `Set-Location -LiteralPath 'C:\it''s\here'`) {
		t.Errorf("single quote should be doubled:\n%s", s)
	}
}
