package server

import (
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeTemp(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLockAcquireConflictReentrantRelease(t *testing.T) {
	lr := newLockRegistry()
	now := time.Now()
	f := writeTemp(t, "a.txt", "hello")

	g, conflict := lr.tryAcquire(holder{owner: "owner1"}, []string{f}, time.Hour, false, "", now)
	if conflict != nil {
		t.Fatalf("first acquire conflicted: %+v", conflict)
	}
	if len(g) != 1 || g[0].Size != 5 {
		t.Fatalf("bad grant/baseline: %+v", g)
	}
	tok := g[0].Token

	// Different owner is blocked (non-blocking try-lock => conflict).
	if _, c2 := lr.tryAcquire(holder{owner: "owner2"}, []string{f}, time.Hour, false, "", now); c2 == nil {
		t.Fatal("owner2 should have been blocked")
	}
	// Same owner re-locking is reentrant: same fencing token, no conflict.
	g3, c3 := lr.tryAcquire(holder{owner: "owner1"}, []string{f}, time.Hour, false, "", now)
	if c3 != nil || g3[0].Token != tok {
		t.Fatalf("reentrant lock changed token or conflicted: tok=%s got=%+v c=%+v", tok, g3, c3)
	}
	// Fencing: owner+token must match.
	if lr.verifyOwner("owner1", f, tok, now) == nil {
		t.Fatal("verifyOwner rejected the real owner")
	}
	if lr.verifyOwner("owner2", f, tok, now) != nil {
		t.Fatal("verifyOwner accepted a non-owner")
	}
	if lr.verifyOwner("owner1", f, "wrongtoken", now) != nil {
		t.Fatal("verifyOwner accepted a wrong token")
	}
	// Release frees it for others.
	lr.release("owner1", []string{f}, []string{tok})
	if _, c4 := lr.tryAcquire(holder{owner: "owner2"}, []string{f}, time.Hour, false, "", now); c4 != nil {
		t.Fatal("owner2 still blocked after release")
	}
}

func TestLockAllOrNothing(t *testing.T) {
	lr := newLockRegistry()
	now := time.Now()
	a := writeTemp(t, "a", "x")
	b := writeTemp(t, "b", "x")
	c := writeTemp(t, "c", "x")

	if _, conf := lr.tryAcquire(holder{owner: "o1"}, []string{a, b}, time.Hour, false, "", now); conf != nil {
		t.Fatal("o1 could not lock a,b")
	}
	// o2 wants b,c — conflicts on b, must acquire NOTHING (not even c).
	if _, conf := lr.tryAcquire(holder{owner: "o2"}, []string{b, c}, time.Hour, false, "", now); conf == nil {
		t.Fatal("expected conflict on b")
	}
	// c must still be free.
	if g, conf := lr.tryAcquire(holder{owner: "o3"}, []string{c}, time.Hour, false, "", now); conf != nil || len(g) != 1 {
		t.Fatal("c got locked despite all-or-nothing")
	}
}

func TestLockExpiry(t *testing.T) {
	lr := newLockRegistry()
	now := time.Now()
	f := writeTemp(t, "a", "x")

	g, _ := lr.tryAcquire(holder{owner: "o1"}, []string{f}, time.Millisecond, false, "", now)
	later := now.Add(time.Second)
	// Expired => owner can no longer commit, and a new owner may take it.
	if lr.verifyOwner("o1", f, g[0].Token, later) != nil {
		t.Fatal("expired lock still verifies for old owner")
	}
	if _, conf := lr.tryAcquire(holder{owner: "o2"}, []string{f}, time.Hour, false, "", later); conf != nil {
		t.Fatal("expired lock still blocks a new owner")
	}
}

func TestRenewExtends(t *testing.T) {
	lr := newLockRegistry()
	now := time.Now()
	f := writeTemp(t, "a", "x")
	g, _ := lr.tryAcquire(holder{owner: "o1"}, []string{f}, 50*time.Millisecond, false, "", now)

	// Renew before expiry with a long ttl.
	if !lr.renew("o1", []string{f}, []string{g[0].Token}, time.Hour, now.Add(10*time.Millisecond)) {
		t.Fatal("renew by owner failed")
	}
	// Still valid well past the original 50ms.
	if lr.verifyOwner("o1", f, g[0].Token, now.Add(time.Second)) == nil {
		t.Fatal("renew did not extend the lease")
	}
	// Non-owner cannot renew.
	if lr.renew("o2", []string{f}, []string{g[0].Token}, time.Hour, now) {
		t.Fatal("non-owner renew succeeded")
	}
}

func TestFileCRC(t *testing.T) {
	f := writeTemp(t, "a", "hello")
	crc, size := fileCRC(f)
	if size != 5 || crc == 0 {
		t.Fatalf("fileCRC=%d size=%d", crc, size)
	}
	if _, s := fileCRC(filepath.Join(t.TempDir(), "nope")); s != -1 {
		t.Fatal("missing file should report size -1")
	}
}

// A hash computed while streaming must agree with hashing a whole-file read.
// The sizes cover the ones a chunked copy gets wrong: empty, one byte, and a
// body several times the buffer io.Copy uses internally.
func TestFileCRCStreamedMatchesWholeFileRead(t *testing.T) {
	refCRC := func(p string) (uint32, int64) {
		b, err := os.ReadFile(p)
		if err != nil {
			return 0, -1
		}
		return crc32.ChecksumIEEE(b), int64(len(b))
	}
	for _, size := range []int{0, 1, 31, 32 << 10, 100 << 10, 1 << 20} {
		f := filepath.Join(t.TempDir(), "body.bin")
		if err := os.WriteFile(f, patternBytes(size), 0o644); err != nil {
			t.Fatal(err)
		}
		wantCRC, wantSize := refCRC(f)
		gotCRC, gotSize := fileCRC(f)
		if gotCRC != wantCRC || gotSize != wantSize {
			t.Errorf("size %d: fileCRC = (%d,%d), want (%d,%d)", size, gotCRC, gotSize, wantCRC, wantSize)
		}
	}
}

// Reading a different body must yield a different CRC. Without this, a streamed
// version that never feeds the hash would still satisfy the equivalence above.
func TestFileCRCChangesWithContent(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "a.bin")
	second := filepath.Join(dir, "b.bin")
	if err := os.WriteFile(first, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte("hellp"), 0o644); err != nil {
		t.Fatal(err)
	}
	crcA, _ := fileCRC(first)
	crcB, _ := fileCRC(second)
	if crcA == crcB {
		t.Fatal("different content produced the same CRC")
	}
}

// A directory and a missing path both have to report size -1, because the lock
// registry treats any negative size as "nothing to compare" rather than hashing
// garbage.
func TestFileCRCNonFilePaths(t *testing.T) {
	if _, size := fileCRC(t.TempDir()); size != -1 {
		t.Errorf("directory reported size %d, want -1", size)
	}
	if _, size := fileCRC(filepath.Join(t.TempDir(), "absent.bin")); size != -1 {
		t.Errorf("missing path reported size %d, want -1", size)
	}
}

func benchFileCRC(b *testing.B, streamed bool) {
	dir := b.TempDir()
	path := filepath.Join(dir, "big.bin")
	if err := os.WriteFile(path, patternBytes(32<<20), 0o644); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(32 << 20)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if streamed {
			fileCRC(path)
			continue
		}
		if b, err := os.ReadFile(path); err == nil {
			crc32.ChecksumIEEE(b)
		}
	}
}

func BenchmarkFileCRCWholeFile(b *testing.B) { benchFileCRC(b, false) }
func BenchmarkFileCRCStreamed(b *testing.B)  { benchFileCRC(b, true) }

func TestHardLockBlocksExternalWrite(t *testing.T) {
	lr := newLockRegistry()
	now := time.Now()
	f := writeTemp(t, "hard.txt", "original")

	g, conflict := lr.tryAcquire(holder{owner: "o1"}, []string{f}, time.Hour, true, "", now) // hard
	if conflict != nil {
		t.Fatalf("hard acquire failed: %+v", conflict)
	}
	// While the deny-write handle is held, an external write must fail.
	if err := os.WriteFile(f, []byte("x"), 0o644); err == nil {
		t.Fatal("external write should be blocked while hard-locked")
	}
	// Releasing closes the handle => file writable again.
	lr.release("o1", []string{f}, []string{g[0].Token})
	if err := os.WriteFile(f, []byte("after"), 0o644); err != nil {
		t.Fatalf("write after release failed: %v", err)
	}
}

func TestHardLockRefusedWhenFileBusy(t *testing.T) {
	lr := newLockRegistry()
	now := time.Now()
	f := writeTemp(t, "busy.txt", "x")

	// Simulate the user holding it open for write.
	wf, err := os.OpenFile(f, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer wf.Close()

	if _, conflict := lr.tryAcquire(holder{owner: "o1"}, []string{f}, time.Hour, true, "", now); conflict == nil {
		t.Fatal("hard-lock should be refused when the file is open for write elsewhere")
	}
}

func TestHardLockExpiryReleasesHandle(t *testing.T) {
	lr := newLockRegistry()
	now := time.Now()
	f := writeTemp(t, "exp.txt", "x")

	lr.tryAcquire(holder{owner: "o1"}, []string{f}, time.Millisecond, true, "", now)
	// After expiry, a new acquire prunes the old entry and closes its handle,
	// so an external write succeeds again.
	later := now.Add(time.Second)
	lr.tryAcquire(holder{owner: "o2"}, []string{f}, time.Millisecond, false, "", later) // triggers prune of o1
	time.Sleep(5 * time.Millisecond)
	lr.tryAcquire(holder{owner: "o3"}, []string{f}, time.Millisecond, false, "", later.Add(time.Second)) // prune o2 too
	if err := os.WriteFile(f, []byte("free"), 0o644); err != nil {
		t.Fatalf("handle not released after expiry: %v", err)
	}
}
