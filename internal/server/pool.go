package server

import (
	"io"
	"os/exec"
	"sync"
)

// warmProc is a pre-started pwsh blocked reading its stdin, ready to run exactly
// one fed task file then exit. Single-use by design: a fresh process per command
// means no env var / variable / cwd state leaks between commands.
type warmProc struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	out   *capBuffer
	err   *capBuffer
}

// killProc terminates a warm process and its descendants. Safe on a zero proc.
func killProc(wp *warmProc) {
	if wp != nil && wp.cmd != nil && wp.cmd.Process != nil {
		killTree(wp.cmd.Process.Pid)
	}
}

// warmPool keeps a target number of pre-started pwsh processes idle and ready, so
// a synchronous `run` skips the ~150ms PowerShell cold start. Processes are
// single-use: taking one triggers a refill, and a burst beyond the idle count
// spawns on demand (temporary growth) rather than blocking. spawn/kill are
// injected so the pool mechanics are unit-testable without launching real pwsh.
type warmPool struct {
	mu     sync.Mutex
	ch     chan *warmProc
	closed bool
	size   int
	spawn  func() (*warmProc, error)
	kill   func(*warmProc)
}

// newWarmPool creates a pool targeting size idle processes and starts filling it.
func newWarmPool(size int, spawn func() (*warmProc, error), kill func(*warmProc)) *warmPool {
	p := &warmPool{ch: make(chan *warmProc, size), size: size, spawn: spawn, kill: kill}
	for i := 0; i < size; i++ {
		go p.add()
	}
	return p
}

// add spawns one process and hands it to put (which keeps or discards it).
func (p *warmPool) add() {
	wp, err := p.spawn()
	if err != nil || wp == nil {
		return
	}
	p.put(wp)
}

// put stores a fresh process if there is room and the pool is open; otherwise it
// kills it (pool already at target, or shutting down).
func (p *warmPool) put(wp *warmProc) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		p.kill(wp)
		return
	}
	select {
	case p.ch <- wp:
	default:
		p.kill(wp) // already at target — discard the extra
	}
}

// take returns an idle process, or nil if none are ready (caller spawns on demand).
func (p *warmPool) take() *warmProc {
	select {
	case wp := <-p.ch:
		return wp
	default:
		return nil
	}
}

// refill asynchronously starts one replacement, back toward the target size.
func (p *warmPool) refill() { go p.add() }

// drain marks the pool closed and kills every idle process. Called at shutdown so
// pooled pwsh do not linger after remoted exits (Windows does not reap children).
func (p *warmPool) drain() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for {
		select {
		case wp := <-p.ch:
			p.kill(wp)
		default:
			return
		}
	}
}
