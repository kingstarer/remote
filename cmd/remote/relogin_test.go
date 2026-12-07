package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"remote/internal/client"
)

// A certificate login needs nobody — it is a signature with a key already on
// this machine — so an expired session is renewed and the command run again,
// instead of stopping every agent after a quiet night with "log in again".
func TestRetryAfterRelogin(t *testing.T) {
	calls, logins := 0, 0
	var notes []string
	note := func(s string) { notes = append(notes, s) }
	err := retryAfterRelogin("ls", func() error {
		calls++
		if calls == 1 {
			return fmt.Errorf("ls: %w", client.ErrTokenExpired)
		}
		return nil
	}, func() error { logins++; return nil }, note)
	if err != nil || calls != 2 || logins != 1 || len(notes) != 1 {
		t.Errorf("renew and rerun: err=%v calls=%d logins=%d notes=%q", err, calls, logins, notes)
	}

	calls, logins = 0, 0
	err = retryAfterRelogin("ls", func() error { calls++; return client.ErrTokenExpired },
		func() error { logins++; return nil }, note)
	if !errors.Is(err, client.ErrTokenExpired) || calls != 2 || logins != 1 {
		t.Errorf("an expiry right after logging in must be reported, not looped: err=%v calls=%d logins=%d", err, calls, logins)
	}

	err = retryAfterRelogin("ls", func() error { return client.ErrTokenExpired },
		func() error { return errors.New("no identity key for \"95\"") }, note)
	if !errors.Is(err, client.ErrTokenExpired) || !strings.Contains(err.Error(), "no identity key") {
		t.Errorf("when logging in is not possible, say why: %v", err)
	}

	boom := errors.New("boom")
	err = retryAfterRelogin("ls", func() error { return boom }, func() error {
		t.Error("logged in again for an error that is not an expiry")
		return nil
	}, note)
	if err != boom {
		t.Errorf("other errors pass through: %v", err)
	}

	for _, verb := range []string{"login", "logout", "keygen", "server", "use"} {
		logins = 0
		_ = retryAfterRelogin(verb, func() error { return client.ErrTokenExpired }, func() error { logins++; return nil }, note)
		if logins != 0 {
			t.Errorf("%s manages sessions itself and must not trigger an automatic login", verb)
		}
	}
}

// A command run a second time must see the same standard input: `run --stdin`
// would otherwise send an empty command after logging in again.
func TestReadStdinOnce(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = old }()
	_, _ = w.WriteString("Write-Output hi")
	_ = w.Close()
	if a, b := string(readStdin()), string(readStdin()); a != "Write-Output hi" || b != a {
		t.Errorf("readStdin twice = %q, %q", a, b)
	}
}
