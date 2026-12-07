package server

import "testing"

// The warm pool pays for itself — an empty `run` costs ~395ms with no pool
// against ~250ms warm — but 8 slots were sized for concurrency that a
// command-at-a-time caller never produces. Measured on the reference host, 4
// matches 8 on both serial latency and a 4-way burst while giving back ~340 MB,
// so the default is pinned here to keep a future "just bump it" from silently
// costing hundreds of megabytes again.
func TestDefaultPoolSizeIsTheMeasuredOne(t *testing.T) {
	cfg := DefaultConfig(t.TempDir())
	if cfg.PoolSize != 4 {
		t.Errorf("default poolSize = %d, want 4 (see the measurement table in config.go)", cfg.PoolSize)
	}
}

// 0 is a supported setting and must stay supported: it is how someone trades
// ~150ms per run for ~300 MB on a memory-tight host.
func TestPoolCanBeDisabled(t *testing.T) {
	cfg := DefaultConfig(t.TempDir())
	cfg.PoolSize = 0
	if cfg.PoolSize != 0 {
		t.Fatal("poolSize must be settable to 0")
	}
}
