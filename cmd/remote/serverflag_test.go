package main

import (
	"strings"
	"testing"
)

// --server has to work on either side of the verb: the remote<name> wrapper
// scripts put it first, a human typing by hand puts it last. Handling only the
// second case turned the flag itself into an unknown command.
func TestTakeServerFlagWorksOnEitherSideOfTheVerb(t *testing.T) {
	cases := []struct {
		in   []string
		want string
		rest []string
	}{
		{[]string{"--server", "work", "run", "hostname"}, "work", []string{"run", "hostname"}},
		{[]string{"run", "--server", "work", "hostname"}, "work", []string{"run", "hostname"}},
		{[]string{"--server=work", "run"}, "work", []string{"run"}},
		{[]string{"run", "hostname"}, "", []string{"run", "hostname"}},
		// Everything after -- is positional, so a --server there is data, not a
		// flag: grep must still be able to search for the literal string.
		{[]string{"grep", "--", "--server", "x"}, "", []string{"grep", "--", "--server", "x"}},
	}
	for _, tc := range cases {
		selectedServer = ""
		got := takeServerFlag(tc.in)
		if selectedServer != tc.want {
			t.Errorf("%v: selected %q, want %q", tc.in, selectedServer, tc.want)
		}
		if strings.Join(got, " ") != strings.Join(tc.rest, " ") {
			t.Errorf("%v: remaining args %v, want %v", tc.in, got, tc.rest)
		}
	}
	selectedServer = ""
}
