package server

import (
	"strings"
	"testing"
	"time"

	"remote/internal/proto"
)

// A lock reported as owner=afaf471d tells a blocked agent nothing actionable.
// The server already knows which registered client the session logged in as, so
// the lock records it and "who holds this?" answers with a machine.
func TestLockRecordsTheHoldingClient(t *testing.T) {
	lr, p := reasonFixture(t)
	now := time.Now()
	h := holder{owner: "tok123456789", client: "hub-137", srcIP: "192.0.2.137"}

	if _, conf := lr.tryAcquire(h, []string{p}, time.Hour, false, "精简 AGENTS", now); conf != nil {
		t.Fatalf("lock should succeed: %+v", conf)
	}
	got := lr.list(h.owner, now)[0]
	if got.Client != "hub-137" || got.SrcIP != "192.0.2.137" {
		t.Errorf("client/srcIP not recorded: %+v", got)
	}
	if got.Owner == "" {
		t.Error("the session id must stay: two agents on one machine share a client entry")
	}
}

// The collision report is the whole point — it must name the machine.
func TestConflictNamesTheHoldingMachine(t *testing.T) {
	lr, p := reasonFixture(t)
	now := time.Now()
	lr.tryAcquire(holder{owner: "o1", client: "hub-137", srcIP: "192.0.2.137"},
		[]string{p}, time.Hour, false, "精简 AGENTS", now)

	_, conf := lr.tryAcquire(holder{owner: "o2", client: "hub-135"}, []string{p}, time.Hour, false, "", now)
	if conf == nil {
		t.Fatal("expected a conflict")
	}
	if conf.Client != "hub-137" || conf.SrcIP != "192.0.2.137" {
		t.Errorf("conflict should name the holder: %+v", conf)
	}

	label := holderLabel(conf)
	for _, want := range []string{"hub-137", "192.0.2.137", "session"} {
		if !strings.Contains(label, want) {
			t.Errorf("holderLabel missing %q: %q", want, label)
		}
	}
}

// Locks persisted before the server knew about clients (or taken by a session
// the server can no longer resolve) must still render something usable.
func TestHolderLabelFallsBackToTheSession(t *testing.T) {
	label := holderLabel(&proto.LockInfo{Owner: "afaf471d"})
	if label != "afaf471d" {
		t.Errorf("with no client the session id is all there is, got %q", label)
	}
}

// Client identity has to survive a remoted restart along with the lock.
func TestHoldingClientSurvivesExportImport(t *testing.T) {
	lr, p := reasonFixture(t)
	now := time.Now()
	lr.tryAcquire(holder{owner: "o1", client: "hub-137", srcIP: "192.0.2.137"},
		[]string{p}, time.Hour, false, "r", now)

	restored := newLockRegistry()
	restored.importLocks(lr.export(), now)
	got := restored.list("o1", now)
	if len(got) != 1 {
		t.Fatalf("expected 1 restored lock, got %d", len(got))
	}
	if got[0].Client != "hub-137" || got[0].SrcIP != "192.0.2.137" {
		t.Errorf("holder identity lost across restart: %+v", got[0])
	}
}
