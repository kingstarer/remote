package main

import (
	"errors"
	"strings"
	"testing"

	"remote/internal/client"
)

// The server refuses a token without saying why. When the session is simply
// gone (revoked, or lost with the server's state), logging in again settles it;
// when the login is refused too, that is reported once, not retried.
func TestRetryAfterReloginOnRefusedSession(t *testing.T) {
	calls, logins := 0, 0
	var notes []string
	err := retryAfterRelogin("cat", func() error {
		calls++
		if calls == 1 {
			return client.ErrUnauthorized
		}
		return nil
	}, func() error { logins++; return nil }, func(s string) { notes = append(notes, s) })
	if err != nil || calls != 2 || logins != 1 || len(notes) != 1 || !strings.Contains(notes[0], "refused") {
		t.Errorf("refused session: err=%v calls=%d logins=%d notes=%q", err, calls, logins, notes)
	}

	calls, logins = 0, 0
	err = retryAfterRelogin("cat", func() error { calls++; return client.ErrUnauthorized },
		func() error { logins++; return errors.New("login rejected: unauthorized") }, func(string) {})
	if !errors.Is(err, client.ErrUnauthorized) || calls != 1 || logins != 1 || !strings.Contains(err.Error(), "login rejected") {
		t.Errorf("refused login must be reported once with its reason: err=%v calls=%d logins=%d", err, calls, logins)
	}
}

// A session cached before `remote use --addr` moved the profile still names the
// old address, and using it would send the command to the machine the profile
// no longer points at.
func TestCachedSession(t *testing.T) {
	blob := client.Session{TokenId: "t1", KeyPath: `C:\k`, Addr: "192.0.2.95:9135"}.Encode()
	if s, ok := cachedSession(blob, "192.0.2.95:9135"); !ok || s.TokenId != "t1" {
		t.Errorf("matching address: %+v, %v", s, ok)
	}
	if _, ok := cachedSession(blob, "192.0.2.96:9135"); ok {
		t.Error("a session for another address was used")
	}
	if _, ok := cachedSession("not base64!", "192.0.2.95:9135"); ok {
		t.Error("a corrupt cache was used")
	}
	if _, ok := cachedSession("", "192.0.2.95:9135"); ok {
		t.Error("no cache, no session")
	}
}
