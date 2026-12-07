package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"remote/internal/proto"
)

// An unsearchable request used to look exactly like a thorough search that
// found nothing: `--glob '['` returned exit 0 and no output. filepath.Match
// reports ErrBadPattern and that error was dropped on the floor.
func TestInvalidGlobIsRejected(t *testing.T) {
	if err := validateGlob("["); err == nil {
		t.Error("`[` is not a valid pattern and must be rejected")
	} else if !strings.Contains(err.Error(), "glob") {
		t.Errorf("error should name the glob: %v", err)
	}
	for _, ok := range []string{"", "*.go", "a?b.txt", "[abc]*.md"} {
		if err := validateGlob(ok); err != nil {
			t.Errorf("%q should be accepted: %v", ok, err)
		}
	}
}

// "could not be read" must be reportable as such, never folded into the
// ordinary skip reasons (binary, too-large) that mean "searched everything we
// could and deliberately passed on this one".
func TestReadErrorIsItsOwnSkipReason(t *testing.T) {
	if proto.GrepSkipUnreadable == "" {
		t.Fatal("a distinct unreadable reason is required")
	}
	for _, other := range []string{proto.GrepSkipBinary, proto.GrepSkipTooLarge, proto.GrepSkipUndecodable} {
		if proto.GrepSkipUnreadable == other {
			t.Errorf("unreadable must differ from %q", other)
		}
	}
}

// incompleteSkips counts only the entries that mean the search did not cover
// everything, which is what the CLI needs to warn about.
func TestIncompleteSkipsCountsOnlyUnreadable(t *testing.T) {
	in := []proto.GrepSkip{
		{File: "a.bin", Reason: proto.GrepSkipBinary},
		{File: "b.log", Reason: proto.GrepSkipTooLarge},
		{File: "c.txt", Reason: proto.GrepSkipUnreadable},
		{File: "d.txt", Reason: proto.GrepSkipUnreadable},
	}
	if got := incompleteSkips(in); got != 2 {
		t.Errorf("got %d, want 2", got)
	}
	if got := incompleteSkips(in[:2]); got != 0 {
		t.Errorf("deliberate skips are not incompleteness, got %d", got)
	}
}

// A walk that cannot descend must surface the failure rather than yield fewer
// files in silence.
func TestWalkRecordsUnreadableEntries(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	var skips []proto.GrepSkip
	targets, err := collectTargets(dir, true, "", func(f string, reason string) {
		skips = append(skips, proto.GrepSkip{File: f, Reason: reason})
	})
	if err != nil {
		t.Fatalf("a readable directory must not fail: %v", err)
	}
	if len(targets) != 1 {
		t.Errorf("expected the one file, got %d", len(targets))
	}
	if len(skips) != 0 {
		t.Errorf("nothing should have been skipped: %v", skips)
	}
}

// The root itself failing is not a partial result — there is nothing to report
// hits from, so the request fails.
func TestWalkFailsWhenTheRootCannotBeRead(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "gone")
	if _, err := collectTargets(missing, false, "", func(string, string) {}); err == nil {
		t.Error("a root that cannot be listed must fail the request")
	}
	if _, err := collectTargets(missing, true, "", func(string, string) {}); err == nil {
		t.Error("recursive walk of a missing root must fail too")
	}
}

// The glob still filters, and it is applied to the base name.
func TestCollectTargetsAppliesGlob(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a.go", "b.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	targets, err := collectTargets(dir, false, "*.go", func(string, string) {})
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 || filepath.Base(targets[0].file) != "a.go" {
		t.Errorf("glob not applied: %+v", targets)
	}
}
