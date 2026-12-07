package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Windows process-creation flags for a windowless, detached background child.
const (
	createNoWindow        = 0x08000000
	createNewProcessGroup = 0x00000200
)

func pidfilePath() string { return filepath.Join(DataDir(), "remoted.pid") }

// shutdownSentinelPath is the file `remoted stop` drops to ask the running
// daemon to shut down gracefully; Serve() polls for it. A file is used (not a
// signal or a network endpoint) because the daemon is windowless and detached.
func shutdownSentinelPath() string { return filepath.Join(DataDir(), "shutdown") }

// pidAlive reports whether a process with pid is still running. It parses
// tasklist's CSV output locale-independently: a matching row always begins with
// a quoted image name (`"remoted.exe",...`), while the "no tasks" message never
// starts with a quote, on any Windows display language.
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	out, err := exec.Command("tasklist", "/FI", "PID eq "+strconv.Itoa(pid), "/NH", "/FO", "CSV").Output()
	if err != nil {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(string(out)), "\"")
}

func writePidfile() {
	_ = os.WriteFile(pidfilePath(), []byte(strconv.Itoa(os.Getpid())), 0o600)
}

func removePidfile() { _ = os.Remove(pidfilePath()) }

func readPidfile() int {
	b, err := os.ReadFile(pidfilePath())
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return pid
}

// isUp probes the local listener — the functional "is the daemon alive" check,
// more reliable than a bare pid liveness test.
func isUp(cfg Config) bool {
	c := &http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get("http://127.0.0.1:" + portOf(cfg.Listen) + "/ping")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// Start launches `remoted serve` as a windowless, detached background process
// and returns immediately (nginx-style). The child survives the parent exit.
func Start() error {
	cfg, err := LoadConfig(ConfigPath(DataDir()))
	if err != nil {
		return fmt.Errorf("no config (run `remoted install` first): %w", err)
	}
	if isUp(cfg) {
		fmt.Printf("already running (pid %d), listening on %s\n", readPidfile(), cfg.Listen)
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	_ = os.MkdirAll(cfg.LogDir, 0o700)
	logf, err := os.OpenFile(filepath.Join(cfg.LogDir, "remoted.out.log"),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()

	cmd := exec.Command(exe, "serve")
	cmd.Stdin = nil
	cmd.Stdout = logf
	cmd.Stderr = logf
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow | createNewProcessGroup,
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release() // detach: do not wait, do not tie lifetimes

	// Poll until it answers, so `start` reports real readiness.
	for i := 0; i < 20; i++ {
		if isUp(cfg) {
			fmt.Printf("started (pid %d), listening on %s\n", readPidfile(), cfg.Listen)
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("spawned child but it is not answering on %s; see %s",
		cfg.Listen, filepath.Join(cfg.LogDir, "remoted.out.log"))
}

// Stop shuts the daemon down gracefully: it drops the shutdown sentinel the
// daemon watches for, then waits for it to drain in-flight requests, flush
// session/lock state, and exit on its own. Only if it does not exit within
// gracefulStopWait do we fall back to a hard taskkill. Waiting on actual process
// exit (not the port) matters: the daemon stops accepting connections the moment
// it begins draining, so the port frees well before the exe is released.
func Stop() error {
	cfg, _ := LoadConfig(ConfigPath(DataDir()))
	pid := readPidfile()
	if pid <= 0 {
		pid = listenerPid(portOf(cfg.Listen))
	}
	if pid <= 0 && !isUp(cfg) {
		_ = os.Remove(shutdownSentinelPath()) // clear any stray sentinel
		fmt.Println("not running")
		return nil
	}

	// gone reports that the daemon has fully exited. Prefer pid liveness; fall
	// back to the listener probe only when we could not resolve a pid.
	gone := func() bool {
		if pid > 0 {
			return !pidAlive(pid)
		}
		return !isUp(cfg)
	}

	// Graceful path: drop the sentinel and wait for the daemon to drain and exit.
	if err := os.WriteFile(shutdownSentinelPath(), []byte(time.Now().Format(time.RFC3339)+"\n"), 0o600); err == nil {
		deadline := time.Now().Add(gracefulStopWait)
		for time.Now().Before(deadline) {
			if gone() {
				_ = os.Remove(shutdownSentinelPath())
				removePidfile()
				fmt.Printf("stopped (pid %d, graceful)\n", pid)
				return nil
			}
			time.Sleep(200 * time.Millisecond)
		}
		_ = os.Remove(shutdownSentinelPath())
		fmt.Fprintln(os.Stderr, "graceful stop timed out; forcing")
	}

	// Fallback: hard kill (re-resolve pid in case it changed).
	if pid <= 0 {
		pid = listenerPid(portOf(cfg.Listen))
	}
	if pid <= 0 {
		fmt.Println("not running")
		return nil
	}
	if err := exec.Command("taskkill", "/F", "/PID", strconv.Itoa(pid)).Run(); err != nil {
		return fmt.Errorf("kill pid %d: %w", pid, err)
	}
	removePidfile()
	fmt.Printf("stopped (pid %d, forced)\n", pid)
	return nil
}

// Status reports whether the daemon is up, with identity from /ping.
func Status() error {
	cfg, err := LoadConfig(ConfigPath(DataDir()))
	if err != nil {
		fmt.Println("not installed (no config)")
		return nil
	}
	if !isUp(cfg) {
		fmt.Printf("stopped (listen %s)\n", cfg.Listen)
		return nil
	}
	c := &http.Client{Timeout: 2 * time.Second}
	resp, _ := c.Get("http://127.0.0.1:" + portOf(cfg.Listen) + "/ping")
	var pr struct {
		Hostname, Version, StartedAt string
		Pid                          int
	}
	if resp != nil {
		defer resp.Body.Close()
		_ = json.NewDecoder(resp.Body).Decode(&pr)
	}
	fmt.Printf("running  pid=%d  listen=%s  version=%s  host=%s  since=%s\n",
		pr.Pid, cfg.Listen, pr.Version, pr.Hostname, pr.StartedAt)
	return nil
}

// ShowConfig prints the effective config with client keys redacted to
// fingerprints — safe to eyeball, never exposes a key.
func ShowConfig() error {
	cfg, err := LoadConfig(ConfigPath(DataDir()))
	if err != nil {
		return err
	}
	view := cfg
	view.Clients = make([]Client, len(cfg.Clients))
	for i, c := range cfg.Clients {
		c.Key = "fp:" + keyFingerprint(c.Key)
		view.Clients[i] = c
	}
	b, _ := json.MarshalIndent(view, "", "  ")
	fmt.Println(string(b))
	fmt.Printf("\n(config file: %s)\n", ConfigPath(DataDir()))
	return nil
}

// Reload validates config.json and bumps its mtime so the running daemon picks
// it up (the server also polls the file, so a hand-edit applies within seconds).
func Reload() error {
	path := ConfigPath(DataDir())
	cfg, err := LoadConfig(path)
	if err != nil {
		return fmt.Errorf("config invalid, not reloading: %w", err)
	}
	now := time.Now()
	_ = os.Chtimes(path, now, now)
	fmt.Printf("reload signaled (%d client(s)); the running daemon applies it within a few seconds\n", len(cfg.Clients))
	return nil
}

// listenerPid finds the PID owning the given local TCP port (fallback for Stop).
func listenerPid(port string) int {
	out, err := exec.Command("netstat", "-ano", "-p", "tcp").Output()
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "LISTENING") && strings.Contains(line, ":"+port+" ") {
			fields := strings.Fields(line)
			if len(fields) > 0 {
				pid, _ := strconv.Atoi(fields[len(fields)-1])
				return pid
			}
		}
	}
	return 0
}
