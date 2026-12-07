package server

import (
	"strconv"
	"testing"
	"time"

	"remote/internal/proto"
)

func TestLockPersistRoundTrip(t *testing.T) {
	lr := newLockRegistry()
	now := time.Now()
	f := writeTemp(t, "p.txt", "hello")
	lr.tryAcquire(holder{owner: "o1"}, []string{f}, time.Hour, false, "", now)

	st := lr.export()
	if len(st) != 1 {
		t.Fatalf("export len = %d", len(st))
	}

	lr2 := newLockRegistry()
	lr2.importLocks(st, now)
	if lr2.verifyOwner("o1", f, st[0].Token, now) == nil {
		t.Fatal("restored lock is not owned by o1")
	}

	// Expired locks are dropped on import.
	lr3 := newLockRegistry()
	lr3.importLocks([]lockState{{Path: normPath(f), Owner: "o", Token: "t", ExpiresAt: now.Add(-time.Hour)}}, now)
	if len(lr3.list("o", now)) != 0 {
		t.Fatal("expired lock should not be restored")
	}
}

func TestSessionPersistRoundTrip(t *testing.T) {
	a := newAuthRegistry(time.Hour, time.Hour)
	now := time.Now()
	lr := a.login(Client{Name: "h", IP: "1.1.1.1", Key: "k"}, "1.1.1.1", now)

	restored := newAuthRegistry(time.Hour, time.Hour)
	restored.importSessions(a.export())

	// A signed request must still validate against the restored session.
	master := []byte("k")
	mk := func(string) ([]byte, bool) { return master, true }
	secret := proto.DeriveTokenSecret(master, lr.TokenId, lr.Salt)
	ts := strconv.FormatInt(now.Unix(), 10)
	body := []byte("{}")
	r := signedTokenReq("GET", "/whoami", body, lr.TokenId, ts, "n1", secret)
	if ae := restored.verifyToken(r, body, "1.1.1.1", now, mk); ae != nil {
		t.Fatalf("restored session rejected a valid request: %s", ae.code)
	}
}
