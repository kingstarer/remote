package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"remote/internal/proto"
)

// syncRunCap bounds how much stdout/stderr a synchronous /run returns inline.
// Anything larger is truncated (full output belongs in an async job).
const syncRunCap = 1 << 20 // 1 MiB per stream

// orphanPipeGrace bounds how long a run keeps reading after its script exits.
// Anything the script leaves running in the background (Start-Process, start /b)
// inherits the output pipes, and the run would otherwise stay open until that
// process exits, even though the script is done. A timeout could not free it
// either: taskkill /T follows parent links and cannot reach a process whose
// parent is gone. Output the script itself wrote is drained well within this.
const orphanPipeGrace = 2 * time.Second

// psPrelude fixes the things that reliably bite when driving PowerShell
// headlessly: output encoding (so non-ASCII does not garble), progress spam on
// stderr, object rendering (tables collapse to nothing without a console width),
// and a stale PATH. remoted keeps the environment it was launched with, so any
// tool installed afterwards (rg, fd, jq …) would need its full path; re-reading
// the current user's PATH on every run makes those tools work by bare name
// without restarting the daemon. It runs before the caller's command inside the
// same script.
const psPrelude = "" +
	"$ErrorActionPreference='Continue'\r\n" +
	"$ProgressPreference='SilentlyContinue'\r\n" +
	"[Console]::OutputEncoding=[System.Text.Encoding]::UTF8\r\n" +
	"$OutputEncoding=[System.Text.Encoding]::UTF8\r\n" +
	"try { $PSStyle.OutputRendering='PlainText' } catch {}\r\n" +
	"try { $Host.UI.RawUI.BufferSize = New-Object System.Management.Automation.Host.Size(512,64) } catch {}\r\n" +
	"try { $__up=[Environment]::GetEnvironmentVariable('Path','User'); if($__up){$env:PATH=$env:PATH+';'+$__up} } catch {}\r\n"

// buildScript composes the temp .ps1 body for one request.
func buildScript(req proto.RunRequest) string {
	// A command read from a .ps1 saved as UTF-8 with a BOM starts with one. Below,
	// it would sit in the middle of the script, where PowerShell reads it as part
	// of the first command name and the run fails yet exits 0.
	cmd := strings.TrimPrefix(req.Cmd, "\ufeff")
	var b bytes.Buffer
	b.WriteString("\ufeff") // UTF-8 BOM: lets Windows PowerShell 5.1 read it too
	b.WriteString(psPrelude)
	if req.Cwd != "" {
		// Single-quote and escape embedded quotes so an odd path cannot break out.
		b.WriteString("Set-Location -LiteralPath '")
		b.WriteString(psEscapeSingle(req.Cwd))
		b.WriteString("'\r\n")
	}
	// PowerShell's location and the process-wide .NET current directory are two
	// different things: Set-Location moves only the former, so [IO.File] and
	// friends keep resolving relative paths against wherever the daemon was
	// started. Pin them together, or the same relative path means two things in
	// one script.
	b.WriteString("[Environment]::CurrentDirectory = $PWD.ProviderPath\r\n")
	if req.Format == "json" {
		b.WriteString("(" + cmd + ") | ConvertTo-Json -Depth 6\r\n")
	} else {
		b.WriteString(cmd)
		b.WriteString("\r\n")
	}
	return b.String()
}

func psEscapeSingle(s string) string {
	out := make([]byte, 0, len(s)+8)
	for i := 0; i < len(s); i++ {
		if s[i] == '\'' {
			out = append(out, '\'', '\'')
		} else {
			out = append(out, s[i])
		}
	}
	return string(out)
}

// runResult is the internal outcome of executing a script.
type runResult struct {
	exitCode   int
	stdout     []byte
	stderr     []byte
	durationMs int64
	timedOut   bool
	truncated  bool
}

// warmCmd is the fixed command every warm/pooled pwsh runs. It reads ONE line
// from stdin — the path to the task .ps1 we hand it — then runs that file and
// exits with its code. Feeding a *path* (pure ASCII) rather than the script
// *text* is the whole trick: PowerShell opens the file and honors its UTF-8 BOM,
// so Chinese, exit codes and separated stdout/stderr all survive — whereas a raw
// stdin script feed is decoded in the console's OEM code page and mangles them.
// InputEncoding=UTF8 keeps even a non-ASCII temp path safe. Pre-starting the
// process pays the ~150ms engine init up front, so a request only waits on
// parse+exec.
const warmCmd = `[Console]::InputEncoding=[System.Text.Encoding]::UTF8; $p=[Console]::In.ReadLine(); & $p; exit $LASTEXITCODE`

// spawnProc starts one warm pwsh blocked on stdin, with output captured up to
// capBytes. It is warming up until it reaches the ReadLine in warmCmd.
func (s *Server) spawnProc(capBytes int) (*warmProc, error) {
	cmd := exec.Command(s.pwsh, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", warmCmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out := newCapBuffer(capBytes)
	errb := newCapBuffer(capBytes)
	cmd.Stdout = out
	cmd.Stderr = errb
	cmd.WaitDelay = orphanPipeGrace
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &warmProc{cmd: cmd, stdin: stdin, out: out, err: errb}, nil
}

// execScript writes the script to a temp .ps1, then runs it in a pre-warmed pwsh
// taken from the pool (or spawned on demand when the pool is empty/off) by
// feeding that process the file path. On timeout the whole process tree is killed
// but any output captured so far is returned — a long command's partial output is
// often the useful part.
func (s *Server) execScript(script string, timeout time.Duration, capBytes int) (runResult, error) {
	return s.execScriptWatched(script, timeout, capBytes, nil)
}

// execScriptWatched is execScript that hands onStart (when non-nil) the pid of the
// process running the script and the buffers collecting its output, before the
// script starts, so the run can be killed and read from outside — which is how
// jobkill stops a sync run and `remote wait` follows one.
func (s *Server) execScriptWatched(script string, timeout time.Duration, capBytes int, onStart func(pid int, stdout, stderr *capBuffer)) (runResult, error) {
	tmp, err := os.CreateTemp(s.cfg.JobDir, "run-*.ps1")
	if err != nil {
		// Fall back to the OS temp dir if JobDir is not writable yet.
		tmp, err = os.CreateTemp("", "run-*.ps1")
		if err != nil {
			return runResult{}, err
		}
	}
	path := tmp.Name()
	_, _ = tmp.WriteString(script)
	_ = tmp.Close()
	defer os.Remove(path)

	// Take a pre-warmed process if one is idle; otherwise spawn on demand (a burst
	// beyond the idle count, or pool disabled). Taking one triggers a refill.
	var wp *warmProc
	if s.pool != nil {
		wp = s.pool.take()
	}
	if wp == nil {
		if wp, err = s.spawnProc(capBytes); err != nil {
			return runResult{}, err
		}
	} else {
		defer s.pool.refill()
	}

	if onStart != nil {
		onStart(wp.cmd.Process.Pid, wp.out, wp.err)
	}
	start := time.Now()
	_, _ = io.WriteString(wp.stdin, path+"\n") // one ASCII line = the task file to run
	_ = wp.stdin.Close()

	done := make(chan error, 1)
	go func() { done <- wp.cmd.Wait() }()

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var res runResult
	select {
	case <-ctx.Done():
		res.timedOut = true
		killTree(wp.cmd.Process.Pid)
		<-done // reap
	case err := <-done:
		// ErrWaitDelay only means the pipes had to be closed on a background
		// process; the script exited 0 (a non-zero exit is an ExitError instead).
		if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
			if ee, ok := err.(*exec.ExitError); ok {
				res.exitCode = ee.ExitCode()
			} else {
				res.exitCode = -1
			}
		}
	}
	res.durationMs = time.Since(start).Milliseconds()
	res.stdout = wp.out.Bytes()
	res.stderr = wp.err.Bytes()
	res.truncated = wp.out.isTruncated() || wp.err.isTruncated()
	if res.timedOut {
		res.exitCode = -1
	}
	return res, nil
}

// killTree terminates a process and its descendants. On Windows a plain Kill
// leaves children orphaned, so we shell out to taskkill /T which walks the tree.
func killTree(pid int) {
	_ = exec.Command("taskkill", "/F", "/T", "/PID", strconv.Itoa(pid)).Run()
}

// capBuffer is an io.Writer that stops storing after cap bytes but keeps
// counting so callers know truncation happened. It still drains the pipe (the
// child never blocks on a full buffer) by discarding the overflow. It may be read
// while the process is still writing to it.
type capBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	cap       int
	truncated bool
}

// capGrowHint is how much of the cap is reserved up front. A command that
// prints little should not pay for the whole cap, while one that fills it
// should not walk through every doubling on the way there.
const capGrowHint = 64 << 10

// newCapBuffer returns a buffer that keeps at most cap bytes, sized so a
// 1 MiB stream is not copied through a dozen reallocations.
func newCapBuffer(cap int) *capBuffer {
	cb := &capBuffer{cap: cap}
	n := cap
	if n > capGrowHint {
		n = capGrowHint
	}
	if n > 0 {
		cb.buf.Grow(n)
	}
	return cb
}

func (c *capBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cap <= 0 || c.buf.Len() >= c.cap {
		if len(p) > 0 {
			c.truncated = true
		}
		return len(p), nil
	}
	remain := c.cap - c.buf.Len()
	if len(p) <= remain {
		return c.buf.Write(p)
	}
	c.buf.Write(p[:remain])
	c.truncated = true
	return len(p), nil
}

func (c *capBuffer) Bytes() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Bytes()
}

func (c *capBuffer) isTruncated() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.truncated
}

// chunk copies up to jobChunkCap bytes from off, with the total kept so far and
// the offset to ask for next: the contract of an async job's log file, so a
// sync run is followed the same way while its process is still writing.
func (c *capBuffer) chunk(off int64) (data []byte, size, next int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.buf.Bytes()
	size = int64(len(b))
	if off < 0 || off > size {
		off = size
	}
	end := min(size, off+jobChunkCap)
	return append([]byte(nil), b[off:end]...), size, end
}

// pwshPath resolves the shell to run. An explicit config value wins; otherwise
// we probe common locations, preferring PowerShell 7 (pwsh) and falling back to
// Windows PowerShell, which is always present at a fixed, launchable path.
func pwshPath(configured string) string {
	if configured != "" {
		return configured
	}
	if p, err := exec.LookPath("pwsh"); err == nil {
		return p
	}
	for _, cand := range []string{
		`C:\Program Files\PowerShell\7\pwsh.exe`,
		filepath.Join(os.Getenv("SystemRoot"), `System32\WindowsPowerShell\v1.0\powershell.exe`),
	} {
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return "powershell.exe"
}
