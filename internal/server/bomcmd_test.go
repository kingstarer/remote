package server

import (
	"strings"
	"testing"
	"time"

	"remote/internal/proto"
)

// Windows editors save .ps1 files as UTF-8 with a BOM, and `run --file` sends the
// file as it is. Inside the composed script that BOM no longer starts the file, so
// PowerShell took it for part of the first command's name — "\ufeffWrite-Output"
// is not recognised — and the run still exited 0, so the caller saw a success.
func TestBuildScriptDropsTheCommandBOM(t *testing.T) {
	for _, format := range []string{"", "json"} {
		script := buildScript(proto.RunRequest{Cmd: "\ufeffGet-Date", Format: format})
		if strings.Count(script, "\ufeff") != 1 || !strings.HasPrefix(script, "\ufeff") {
			t.Errorf("format %q: only the script's own leading BOM may remain:\n%q", format, script)
		}
	}
}

func TestExecScriptRunsACommandWithBOM(t *testing.T) {
	s := testServer(t)
	res, err := s.execScript(buildScript(proto.RunRequest{Cmd: "\ufeffWrite-Output from-bom-file"}), 30*time.Second, syncRunCap)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(res.stdout), "from-bom-file") || len(res.stderr) != 0 || res.exitCode != 0 {
		t.Errorf("exit=%d stdout=%q stderr=%q", res.exitCode, res.stdout, res.stderr)
	}
}
