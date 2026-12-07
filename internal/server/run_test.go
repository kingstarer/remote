package server

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"remote/internal/proto"
)

// testServer builds a minimal Server sufficient for execScript: a JobDir to spool
// the temp .ps1 into, and a resolved shell. These tests drive a real PowerShell,
// so they only run on Windows.
func testServer(t *testing.T) *Server {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("remoted run tests require Windows + PowerShell")
	}
	return &Server{cfg: Config{JobDir: t.TempDir()}, pwsh: pwshPath("")}
}

// TestExecScriptExitCodeAndStreams is the core correctness guard: the path-feed
// must preserve the exit code, keep stdout/stderr separate, and not garble
// non-ASCII (the exact things a raw stdin script feed breaks).
func TestExecScriptExitCodeAndStreams(t *testing.T) {
	s := testServer(t)
	script := buildScript(proto.RunRequest{
		Cmd: `Write-Output "你好-OUT-中文"; [Console]::Error.WriteLine("ERR-错误-中文"); exit 3`,
	})
	res, err := s.execScript(script, 15*time.Second, syncRunCap)
	if err != nil {
		t.Fatal(err)
	}
	if res.exitCode != 3 {
		t.Errorf("exitCode=%d, want 3", res.exitCode)
	}
	if res.timedOut {
		t.Error("unexpected timeout")
	}
	out, errs := string(res.stdout), string(res.stderr)
	if !strings.Contains(out, "你好-OUT-中文") {
		t.Errorf("stdout missing/garbled Chinese: %q", out)
	}
	if !strings.Contains(errs, "ERR-错误-中文") {
		t.Errorf("stderr missing/garbled Chinese: %q", errs)
	}
	if strings.Contains(out, "ERR-错误") {
		t.Errorf("stderr leaked into stdout: %q", out)
	}
}

// TestExecScriptTimeoutKills verifies the timeout path returns promptly (the
// whole tree is killed) and reports timedOut with exit -1.
func TestExecScriptTimeoutKills(t *testing.T) {
	s := testServer(t)
	script := buildScript(proto.RunRequest{Cmd: `Start-Sleep -Seconds 30`})
	start := time.Now()
	res, err := s.execScript(script, 1*time.Second, syncRunCap)
	if err != nil {
		t.Fatal(err)
	}
	if !res.timedOut {
		t.Error("want timedOut=true")
	}
	if res.exitCode != -1 {
		t.Errorf("exitCode=%d, want -1 on timeout", res.exitCode)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("took %v — kill did not interrupt the sleep", elapsed)
	}
}

// TestExecScriptCwd verifies the --cwd routing lands the command in the right dir.
// It probes a uniquely-named short subdir ("cwdprobe", ≤8 chars) rather than the
// raw temp path: t.TempDir() can hand back an 8.3 short path (ADMINI~1) that
// PowerShell canonicalizes to its long form, which a full-path compare trips on.
func TestExecScriptCwd(t *testing.T) {
	s := testServer(t)
	sub := filepath.Join(t.TempDir(), "cwdprobe")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	script := buildScript(proto.RunRequest{Cmd: `(Get-Location).Path`, Cwd: sub})
	res, err := s.execScript(script, 15*time.Second, syncRunCap)
	if err != nil {
		t.Fatal(err)
	}
	if res.exitCode != 0 {
		t.Fatalf("exitCode=%d", res.exitCode)
	}
	if !strings.Contains(string(res.stdout), "cwdprobe") {
		t.Errorf("cwd not applied: out=%q want to contain %q", res.stdout, "cwdprobe")
	}
}

// TestExecScriptJSON verifies --json wrapping returns valid, non-garbled JSON.
func TestExecScriptJSON(t *testing.T) {
	s := testServer(t)
	script := buildScript(proto.RunRequest{Cmd: `[pscustomobject]@{n=1; s="你好"}`, Format: "json"})
	res, err := s.execScript(script, 15*time.Second, syncRunCap)
	if err != nil {
		t.Fatal(err)
	}
	if res.exitCode != 0 {
		t.Errorf("exitCode=%d", res.exitCode)
	}
	out := string(res.stdout)
	if !strings.Contains(out, `"n"`) || !strings.Contains(out, "你好") {
		t.Errorf("json output not as expected: %q", out)
	}
}

// TestExecScriptWithPool runs several commands through a live warm pool: each is
// single-use, and the pool must keep serving correct results as it refills.
func TestExecScriptWithPool(t *testing.T) {
	s := testServer(t)
	s.pool = newWarmPool(2,
		func() (*warmProc, error) { return s.spawnProc(syncRunCap) },
		killProc)
	defer s.pool.drain()
	waitFill(s.pool, 2) // let it warm up so at least the first runs hit the pool

	for i := 0; i < 4; i++ {
		script := buildScript(proto.RunRequest{Cmd: `Write-Output "池-OK-中文"; exit 0`})
		res, err := s.execScript(script, 15*time.Second, syncRunCap)
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if res.exitCode != 0 {
			t.Errorf("run %d exitCode=%d, want 0", i, res.exitCode)
		}
		if !strings.Contains(string(res.stdout), "池-OK-中文") {
			t.Errorf("run %d stdout=%q", i, res.stdout)
		}
	}
}

// TestExecScriptPoolEmptyFallsBackOnDemand verifies that with the pool exhausted
// (size 0-ish via drained), a run still succeeds by spawning on demand.
func TestExecScriptPoolEmptyFallsBackOnDemand(t *testing.T) {
	s := testServer(t)
	s.pool = newWarmPool(1,
		func() (*warmProc, error) { return s.spawnProc(syncRunCap) },
		killProc)
	s.pool.drain() // now closed + empty: take() returns nil → on-demand spawn
	script := buildScript(proto.RunRequest{Cmd: `Write-Output "on-demand"; exit 0`})
	res, err := s.execScript(script, 15*time.Second, syncRunCap)
	if err != nil {
		t.Fatal(err)
	}
	if res.exitCode != 0 || !strings.Contains(string(res.stdout), "on-demand") {
		t.Errorf("on-demand run failed: exit=%d out=%q", res.exitCode, res.stdout)
	}
}

// capBuffer bounds how much of a stream is kept while still accepting every
// byte (the child must never block on a full pipe), so its contract is:
// Bytes() never exceeds cap, truncated turns on exactly when something was
// dropped, and Write always reports the full length it was handed.
func TestCapBufferContract(t *testing.T) {
	cases := []struct {
		name      string
		cap       int
		writes    []string
		wantKept  string
		wantTrunc bool
	}{
		{"under the cap", 100, []string{"abc", "def"}, "abcdef", false},
		{"exactly at the cap", 6, []string{"abc", "def"}, "abcdef", false},
		{"overflowing one write", 4, []string{"abcdef"}, "abcd", true},
		{"overflowing across writes", 5, []string{"abc", "def"}, "abcde", true},
		{"disabled", 0, []string{"abc"}, "", true},
	}
	for _, c := range cases {
		cb := newCapBuffer(c.cap)
		for _, w := range c.writes {
			n, err := cb.Write([]byte(w))
			if err != nil || n != len(w) {
				t.Fatalf("%s: Write(%q) = %d, %v; want %d, nil", c.name, w, n, err, len(w))
			}
		}
		if got := string(cb.Bytes()); got != c.wantKept {
			t.Errorf("%s: kept %q, want %q", c.name, got, c.wantKept)
		}
		if cb.truncated != c.wantTrunc {
			t.Errorf("%s: truncated=%v, want %v", c.name, cb.truncated, c.wantTrunc)
		}
	}
}

// Writes past the cap must not grow the buffer or clear the flag.
func TestCapBufferStaysFull(t *testing.T) {
	cb := newCapBuffer(3)
	if n, _ := cb.Write([]byte("abcd")); n != 4 {
		t.Fatalf("Write returned %d, want the full 4", n)
	}
	for i := 0; i < 100; i++ {
		if n, _ := cb.Write([]byte("more")); n != 4 {
			t.Fatalf("Write after full returned %d, want 4", n)
		}
	}
	if got := string(cb.Bytes()); got != "abc" {
		t.Fatalf("kept %q, want %q", got, "abc")
	}
	if !cb.truncated {
		t.Fatal("truncated flag lost")
	}
}

// The up-front sizing must not change what is kept, only how often the buffer
// is reallocated on the way to the cap.
func benchCapBuffer(b *testing.B, newBuf func(int) *capBuffer) {
	chunk := bytes.Repeat([]byte("x"), 32<<10) // roughly what a pipe hands over at a time
	b.SetBytes(int64(syncRunCap))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cb := newBuf(syncRunCap)
		for written := 0; written < syncRunCap; written += len(chunk) {
			_, _ = cb.Write(chunk)
		}
		if len(cb.Bytes()) != syncRunCap {
			b.Fatalf("kept %d bytes, want %d", len(cb.Bytes()), syncRunCap)
		}
	}
}

func BenchmarkCapBufferPlain(b *testing.B) {
	benchCapBuffer(b, func(c int) *capBuffer { return &capBuffer{cap: c} })
}
func BenchmarkCapBufferPreGrown(b *testing.B) {
	benchCapBuffer(b, newCapBuffer)
}
