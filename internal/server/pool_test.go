package server

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// waitFill polls until the pool holds at least n idle procs or the deadline hits.
func waitFill(p *warmPool, n int) bool {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(p.ch) >= n {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return len(p.ch) >= n
}

func TestWarmPoolFillsToSize(t *testing.T) {
	var spawned int32
	spawn := func() (*warmProc, error) {
		atomic.AddInt32(&spawned, 1)
		return &warmProc{}, nil
	}
	p := newWarmPool(4, spawn, func(*warmProc) {})
	if !waitFill(p, 4) {
		t.Fatalf("pool did not fill to 4, got %d", len(p.ch))
	}
	if got := atomic.LoadInt32(&spawned); got != 4 {
		t.Fatalf("spawned=%d, want 4", got)
	}
}

func TestWarmPoolTakeEmptyReturnsNil(t *testing.T) {
	// spawn always fails → pool stays empty; take must not block, must return nil.
	p := &warmPool{
		ch:    make(chan *warmProc, 2),
		size:  2,
		spawn: func() (*warmProc, error) { return nil, errors.New("no shell") },
		kill:  func(*warmProc) {},
	}
	if wp := p.take(); wp != nil {
		t.Fatalf("take on empty pool = %v, want nil", wp)
	}
}

func TestWarmPoolTakeThenRefill(t *testing.T) {
	var spawned int32
	spawn := func() (*warmProc, error) {
		atomic.AddInt32(&spawned, 1)
		return &warmProc{}, nil
	}
	p := newWarmPool(3, spawn, func(*warmProc) {})
	if !waitFill(p, 3) {
		t.Fatalf("pool did not fill, got %d", len(p.ch))
	}
	if wp := p.take(); wp == nil {
		t.Fatal("take returned nil from a filled pool")
	}
	if len(p.ch) != 2 {
		t.Fatalf("after take len=%d, want 2", len(p.ch))
	}
	p.refill()
	if !waitFill(p, 3) {
		t.Fatalf("refill did not restore to 3, got %d", len(p.ch))
	}
	if got := atomic.LoadInt32(&spawned); got != 4 {
		t.Fatalf("spawned=%d, want 4 (3 initial + 1 refill)", got)
	}
}

func TestWarmPoolDrainKillsAllAndBlocksRefill(t *testing.T) {
	var killed int32
	p := newWarmPool(5,
		func() (*warmProc, error) { return &warmProc{}, nil },
		func(*warmProc) { atomic.AddInt32(&killed, 1) })
	if !waitFill(p, 5) {
		t.Fatalf("pool did not fill, got %d", len(p.ch))
	}
	p.drain()
	if len(p.ch) != 0 {
		t.Fatalf("after drain len=%d, want 0", len(p.ch))
	}
	if got := atomic.LoadInt32(&killed); got != 5 {
		t.Fatalf("killed=%d, want 5", got)
	}
	if wp := p.take(); wp != nil {
		t.Fatal("take after drain should be nil")
	}
	// A late put (e.g. an in-flight spawn finishing after drain) must be killed,
	// not enqueued — otherwise a pwsh would linger after shutdown.
	p.put(&warmProc{})
	if len(p.ch) != 0 {
		t.Fatal("put after drain enqueued a proc")
	}
	if got := atomic.LoadInt32(&killed); got != 6 {
		t.Fatalf("killed=%d after post-drain put, want 6", got)
	}
}

func TestWarmPoolDiscardsBeyondSize(t *testing.T) {
	var killed int32
	p := &warmPool{
		ch:    make(chan *warmProc, 2),
		size:  2,
		spawn: func() (*warmProc, error) { return &warmProc{}, nil },
		kill:  func(*warmProc) { atomic.AddInt32(&killed, 1) },
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ { // 4 adds into a size-2 pool → 2 kept, 2 killed
		wg.Add(1)
		go func() { defer wg.Done(); p.add() }()
	}
	wg.Wait()
	if len(p.ch) != 2 {
		t.Fatalf("pool len=%d, want 2", len(p.ch))
	}
	if got := atomic.LoadInt32(&killed); got != 2 {
		t.Fatalf("killed=%d, want 2", got)
	}
}
