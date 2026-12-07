package server

import (
	"os"
	"path/filepath"
	"testing"
)

func leftoverTemps(t *testing.T, dir string) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, ".remote-tmp-*"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// The whole point of the temp-file dance is that the target is never in a
// half-written state; replacing must work without deleting the target first.
func TestAtomicWriteReplacesExistingFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(p, []byte("OLD"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(p, []byte("NEW")); err != nil {
		t.Fatalf("atomicWrite: %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != "NEW" {
		t.Errorf("content = %q, want NEW", b)
	}
	if got := leftoverTemps(t, dir); len(got) != 0 {
		t.Errorf("a successful write left temp files behind: %v", got)
	}
}

func TestAtomicWriteCreatesMissingFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "new.txt")
	if err := atomicWrite(p, []byte("X")); err != nil {
		t.Fatalf("atomicWrite: %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != "X" {
		t.Errorf("content = %q", b)
	}
	if got := leftoverTemps(t, dir); len(got) != 0 {
		t.Errorf("temp files left behind: %v", got)
	}
}

// A hard lock denies the rename. Two things must hold: the original survives
// intact (a failed write must not destroy what was there), and nothing is
// littered next to it — this used to leave one .remote-tmp-* per failed attempt.
func TestAtomicWriteOnHardLockedTargetLeavesNoTraceAndKeepsTheOriginal(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "locked.txt")
	if err := os.WriteFile(p, []byte("ORIGINAL"), 0o644); err != nil {
		t.Fatal(err)
	}
	h, ok := holdFileHandle(p)
	if !ok {
		t.Skip("could not take a deny-write handle on this platform")
	}
	defer closeHandle(h)

	if err := atomicWrite(p, []byte("NEW")); err == nil {
		t.Fatal("writing to a hard-locked file should fail")
	}
	if b, _ := os.ReadFile(p); string(b) != "ORIGINAL" {
		t.Errorf("a failed write must leave the original intact, got %q", b)
	}
	if got := leftoverTemps(t, dir); len(got) != 0 {
		t.Errorf("failed write littered the directory: %v", got)
	}
}
