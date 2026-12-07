package server

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"remote/internal/proto"
)

// A script that leaves a process running in the background hands that process
// the run's output pipes: Windows children inherit them whether started through
// `start /b` or through Start-Process with redirected streams, which is how
// fe-dev.ps1 starts its dev server. The run has to end with the script, not with
// whatever the script left behind.

// orphanBudget is how long these runs may take. The background processes live
// about 20 s, well past it, so a run that waits for them fails rather than
// passing slowly.
const orphanBudget = 10 * time.Second

func TestExecScriptReturnsWhenScriptExitsDespiteBackgroundProcess(t *testing.T) {
	// The redirect target stays open in the background process after the test
	// ends, so it cannot live under t.TempDir(), whose cleanup would fail on it.
	redirect := filepath.Join(os.TempDir(), fmt.Sprintf("rmt-orphan-%d.txt", time.Now().UnixNano()))
	cases := []struct {
		name     string
		cmd      string
		wantExit int
	}{
		{
			name:     "start /b",
			cmd:      `cmd /c "start /b ping -n 21 127.0.0.1 >nul"; Write-Output "script-done"; exit 4`,
			wantExit: 4,
		},
		{
			// Exit 0 is the case to cover: Wait then reports that it had to close
			// the pipes instead of an ExitError, and the code must still be 0.
			name:     "Start-Process with redirected output",
			cmd:      `Start-Process ping.exe -ArgumentList '-n','21','127.0.0.1' -RedirectStandardOutput '` + redirect + `' -WindowStyle Hidden; Write-Output "script-done"; exit 0`,
			wantExit: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := testServer(t)
			start := time.Now()
			res, err := s.execScript(buildScript(proto.RunRequest{Cmd: tc.cmd}), time.Minute, syncRunCap)
			if err != nil {
				t.Fatal(err)
			}
			if elapsed := time.Since(start); elapsed > orphanBudget {
				t.Errorf("took %v — the run waited for the background process, not the script", elapsed)
			}
			if res.timedOut {
				t.Error("unexpected timeout")
			}
			if res.exitCode != tc.wantExit {
				t.Errorf("exitCode=%d, want %d", res.exitCode, tc.wantExit)
			}
			if !strings.Contains(string(res.stdout), "script-done") {
				t.Errorf("stdout lost the script's output: %q", res.stdout)
			}
		})
	}
}

// TestExecScriptTimeoutReturnsDespiteBackgroundProcess covers a script still
// running at the deadline whose background process was started by a parent that
// has already exited. taskkill /T walks parent links, so it cannot reach that
// process, and the timeout used to leave the run blocked on the pipes it holds.
func TestExecScriptTimeoutReturnsDespiteBackgroundProcess(t *testing.T) {
	s := testServer(t)
	script := buildScript(proto.RunRequest{
		Cmd: `cmd /c "start /b ping -n 21 127.0.0.1 >nul"; Write-Output "before-sleep"; Start-Sleep -Seconds 60`,
	})
	start := time.Now()
	res, err := s.execScript(script, 2*time.Second, syncRunCap)
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > orphanBudget {
		t.Errorf("took %v — the timeout did not free the run", elapsed)
	}
	if !res.timedOut || res.exitCode != -1 {
		t.Errorf("timedOut=%v exitCode=%d, want true and -1", res.timedOut, res.exitCode)
	}
	if !strings.Contains(string(res.stdout), "before-sleep") {
		t.Errorf("partial output lost: %q", res.stdout)
	}
}
