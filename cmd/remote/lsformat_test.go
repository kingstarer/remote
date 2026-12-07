package main

import (
	"fmt"
	"strings"
	"testing"

	"remote/internal/proto"
)

// The default listing line must stay exactly what it was; --names-only and
// entries that could not be stat'ed are the only new shapes.
func TestFormatLsEntry(t *testing.T) {
	file := proto.LsEntry{Name: "a.log", Size: 1234, ModTime: "2026-09-14T20:00:00+08:00"}
	dir := proto.LsEntry{Name: "sub", IsDir: true, ModTime: "2026-09-14T20:00:00+08:00"}
	bad := proto.LsEntry{Name: "gone.log", Error: "lstat gone.log: no such file"}

	if got, want := formatLsEntry(file, false), fmt.Sprintf("%s %10d  %s  %s", "f", 1234, "2026-09-14T20:00:00", "a.log"); got != want {
		t.Errorf("file line = %q, want %q", got, want)
	}
	if got, want := formatLsEntry(dir, false), fmt.Sprintf("%s %10d  %s  %s", "d", 0, "2026-09-14T20:00:00", "sub"); got != want {
		t.Errorf("dir line = %q, want %q", got, want)
	}
	if got := formatLsEntry(bad, false); !strings.HasPrefix(got, "?") || !strings.Contains(got, "gone.log") || !strings.Contains(got, "no such file") {
		t.Errorf("unreadable entry line = %q", got)
	}
	if got := formatLsEntry(file, true); got != "a.log" {
		t.Errorf("names-only file = %q", got)
	}
	if got := formatLsEntry(dir, true); got != `sub\` {
		t.Errorf("names-only dir = %q", got)
	}
	if got := formatLsEntry(bad, true); !strings.HasPrefix(got, "gone.log") || !strings.Contains(got, "no such file") {
		t.Errorf("names-only unreadable entry = %q", got)
	}
}
