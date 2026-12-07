package server

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// auditLog appends one line per security-relevant event to a month-rotated
// file. On a shared host the source IP alone cannot name the operator, but the
// trail still lets abuse be spotted and timelined.
type auditLog struct {
	mu    sync.Mutex
	dir   string
	month string
	f     *os.File
}

func newAuditLog(dir string) (*auditLog, error) {
	al := &auditLog{dir: dir}
	if err := al.rotate(time.Now()); err != nil {
		return nil, err
	}
	return al, nil
}

func (a *auditLog) rotate(now time.Time) error {
	m := now.Format("2006-01")
	if m == a.month && a.f != nil {
		return nil
	}
	if a.f != nil {
		_ = a.f.Close()
	}
	f, err := os.OpenFile(filepath.Join(a.dir, "audit-"+m+".log"),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	a.f, a.month = f, m
	return nil
}

func (a *auditLog) logf(format string, args ...any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	_ = a.rotate(now)
	if a.f == nil {
		return
	}
	fmt.Fprintf(a.f, "%s %s\n", now.Format(time.RFC3339), fmt.Sprintf(format, args...))
}

// Close releases the current log file (a later logf reopens it). Callers that
// create a log inside a short-lived scope — tests, or a daemon shutting down —
// must close it so the file is not held open.
func (a *auditLog) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.f == nil {
		return nil
	}
	err := a.f.Close()
	a.f = nil
	return err
}
