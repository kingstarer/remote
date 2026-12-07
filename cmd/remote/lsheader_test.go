package main

import "testing"

// The listing alone never says which directory it came from. Whenever the
// caller did not spell the directory out — no path, or a short one — the
// resolved directory has to be echoed, or `ls .` is unreadable: the "." is
// relative to something only the client knows.
func TestLsHeaderShownWhenThePathWasNotSpelledOut(t *testing.T) {
	const base = `D:\code\myproject`
	cases := []struct {
		name     string
		args     []string
		resolved string
		want     string
	}{
		{"no path at all", nil, base, base},
		{"explicit dot", []string{"."}, base, base},
		{"short path", []string{"subdir"}, base + `\subdir`, base + `\subdir`},
		{"forward slashes get rewritten", []string{"src/a"}, base + `\src\a`, base + `\src\a`},
		{"absolute path came through unchanged", []string{`D:\other`}, `D:\other`, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := lsHeader(c.args, c.resolved); got != c.want {
				t.Errorf("lsHeader(%v, %q) = %q, want %q", c.args, c.resolved, got, c.want)
			}
		})
	}
}
