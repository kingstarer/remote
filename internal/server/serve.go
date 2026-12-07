package server

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"
)

// Graceful-shutdown timings. When `remoted stop` drops the shutdown sentinel,
// the daemon stops accepting new requests, lets in-flight ones drain for up to
// gracefulDrainTimeout, flushes session/lock state, then exits. Stop() waits a
// little longer (gracefulStopWait) for that to happen before falling back to a
// hard kill — so the client-side wait must exceed the server-side drain cap.
const (
	gracefulDrainTimeout = 20 * time.Second
	gracefulStopWait     = 25 * time.Second
)

// Serve builds the server from cfg and blocks serving HTTP. It is the body of
// `remoted serve`, launched by the logon scheduled task inside the operator's
// interactive session (required for screenshot and clipboard to work).
func Serve(cfg Config) error {
	s, err := New(cfg)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	writePidfile()
	defer removePidfile()

	// Pre-warm a pool of pwsh processes so a synchronous `run` skips the ~150ms
	// PowerShell cold start; each is used once then discarded (no state leaks).
	// Drained at shutdown so pooled children do not linger (Windows won't reap).
	if cfg.PoolSize > 0 {
		s.pool = newWarmPool(cfg.PoolSize,
			func() (*warmProc, error) { return s.spawnProc(syncRunCap) },
			killProc)
		defer s.pool.drain()
	}

	// Clear any stale shutdown sentinel from a prior run, so we don't exit on boot.
	_ = os.Remove(shutdownSentinelPath())

	// Periodic upkeep: apply config edits (client add/rotate/rm, hand-edits) within
	// a few seconds even with no incoming request, so `remoted reload` is effective;
	// snapshot sessions+locks so a restart restores them; and age out finished jobs
	// so a long-lived daemon neither grows its job map nor its job directories
	// without bound (the sweep self-throttles, see jobSweepInterval).
	stopUpkeep := make(chan struct{})
	go func() {
		t := time.NewTicker(3 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stopUpkeep:
				return
			case <-t.C:
				s.liveClients()
				s.saveState()
				s.jobs.maybeSweep(time.Now())
			}
		}
	}()

	// Watch for the shutdown sentinel that `remoted stop` drops in DataDir. The
	// daemon is a windowless, detached process with no console, so a file poll is
	// the simplest trigger — no extra network surface, no unauthenticated endpoint.
	shutdown := make(chan struct{})
	go func() {
		t := time.NewTicker(200 * time.Millisecond)
		defer t.Stop()
		for range t.C {
			if _, err := os.Stat(shutdownSentinelPath()); err == nil {
				close(shutdown)
				return
			}
		}
	}()

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()

	fmt.Fprintf(os.Stderr, "remoted %s listening on %s (shell: %s)\n", Version, cfg.Listen, s.pwsh)
	s.audit.logf("serve start listen=%s pwsh=%s pid=%d", cfg.Listen, s.pwsh, os.Getpid())

	select {
	case err := <-serveErr:
		// Listener stopped on its own (e.g. bind failure). Snapshot then report.
		close(stopUpkeep)
		s.saveState()
		return err
	case <-shutdown:
		s.audit.logf("graceful shutdown: draining in-flight requests (cap %s)", gracefulDrainTimeout)
		ctx, cancel := context.WithTimeout(context.Background(), gracefulDrainTimeout)
		defer cancel()
		derr := srv.Shutdown(ctx) // stop accepting; wait for in-flight to finish or cap out
		close(stopUpkeep)
		s.saveState()                         // final flush — kills the "last 3s" loss
		_ = os.Remove(shutdownSentinelPath()) // consume the sentinel
		s.audit.logf("graceful shutdown complete (drain=%v)", derr)
		fmt.Fprintln(os.Stderr, "remoted stopped (graceful)")
		return nil
	}
}

// portOf returns the port from a "host:port" listen string.
func portOf(listen string) string {
	_, p, err := net.SplitHostPort(listen)
	if err != nil {
		return "9135"
	}
	return p
}
