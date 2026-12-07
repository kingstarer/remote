package server

import (
	"testing"
	"time"
)

// Reaching the default timeout kills a sync run and throws away its work, while a
// run that merely outlives its caller keeps going and shows up in `remote jobs`.
// So the default errs long: at 60 seconds it killed builds and benchmark suites
// that were doing fine. A run that really is stuck can be found with `remote
// jobs` and stopped with `jobkill`.
func TestDefaultRunTimeoutIsLong(t *testing.T) {
	cfg := DefaultConfig(t.TempDir())
	if got := time.Duration(cfg.DefaultRunMs) * time.Millisecond; got != 30*time.Minute {
		t.Errorf("default run timeout = %v, want 30m", got)
	}
}
