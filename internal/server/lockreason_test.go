package server

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func reasonFixture(t *testing.T) (*lockRegistry, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "f.txt")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	return newLockRegistry(), p
}

// A collision that says only "held by a1b2 until 15:04" tells the blocked agent
// nothing it can act on. The reason is what turns it into a decision.
func TestConflictReportsWhyTheLockIsHeld(t *testing.T) {
	lr, p := reasonFixture(t)
	now := time.Now()

	if _, conf := lr.tryAcquire(holder{owner: "o1"}, []string{p}, time.Hour, false, "精简 AGENTS", now); conf != nil {
		t.Fatalf("first lock should succeed: %+v", conf)
	}
	_, conf := lr.tryAcquire(holder{owner: "o2"}, []string{p}, time.Hour, false, "", now)
	if conf == nil {
		t.Fatal("second owner should collide")
	}
	if conf.Reason != "精简 AGENTS" {
		t.Errorf("conflict should carry the reason, got %q", conf.Reason)
	}
	if conf.AcquiredAt == "" {
		t.Error("conflict should say since when it is held")
	}
}

// `lock` doubles as a renew. Extending a lease must not blank the reason nor
// reset "held since", or a long edit looks like it just started.
func TestRelockKeepsReasonAndAcquiredAt(t *testing.T) {
	lr, p := reasonFixture(t)
	t0 := time.Now()

	lr.tryAcquire(holder{owner: "o1"}, []string{p}, time.Hour, false, "精简 AGENTS", t0)
	first := lr.list("o1", t0)[0]

	later := t0.Add(30 * time.Minute)
	lr.tryAcquire(holder{owner: "o1"}, []string{p}, time.Hour, false, "", later)
	second := lr.list("o1", later)[0]

	if second.Reason != "精简 AGENTS" {
		t.Errorf("re-lock without --reason should keep it, got %q", second.Reason)
	}
	if second.AcquiredAt != first.AcquiredAt {
		t.Errorf("held-since moved: %q -> %q", first.AcquiredAt, second.AcquiredAt)
	}
	if second.ExpiresAt == first.ExpiresAt {
		t.Error("re-lock should still have extended the lease")
	}
}

// An explicit new reason does replace the old one.
func TestRelockWithNewReasonReplacesIt(t *testing.T) {
	lr, p := reasonFixture(t)
	now := time.Now()
	lr.tryAcquire(holder{owner: "o1"}, []string{p}, time.Hour, false, "first", now)
	lr.tryAcquire(holder{owner: "o1"}, []string{p}, time.Hour, false, "second", now)
	if got := lr.list("o1", now)[0].Reason; got != "second" {
		t.Errorf("got %q, want %q", got, "second")
	}
}

// Locks survive a remoted restart; the reason has to survive with them, or the
// upgrade window silently erases why everything is locked.
func TestReasonSurvivesExportImport(t *testing.T) {
	lr, p := reasonFixture(t)
	now := time.Now()
	lr.tryAcquire(holder{owner: "o1"}, []string{p}, time.Hour, false, "精简 AGENTS", now)

	restored := newLockRegistry()
	restored.importLocks(lr.export(), now)

	got := restored.list("o1", now)
	if len(got) != 1 {
		t.Fatalf("expected 1 restored lock, got %d", len(got))
	}
	if got[0].Reason != "精简 AGENTS" {
		t.Errorf("reason lost across restart: %q", got[0].Reason)
	}
	if got[0].AcquiredAt == "" {
		t.Error("acquiredAt lost across restart")
	}
}

// list() must mark the caller's own locks, which is what `locks --mine` filters
// on client-side.
func TestListMarksOwnLocks(t *testing.T) {
	lr, p := reasonFixture(t)
	now := time.Now()
	lr.tryAcquire(holder{owner: "o1"}, []string{p}, time.Hour, false, "mine", now)

	if !lr.list("o1", now)[0].Mine {
		t.Error("owner should see Mine=true")
	}
	if lr.list("o2", now)[0].Mine {
		t.Error("a different owner must not see Mine=true")
	}
}
