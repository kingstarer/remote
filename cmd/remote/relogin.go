package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"remote/internal/client"
)

// Logging in needs nobody when the profile has an identity key: the login is a
// signature made with a key already on this machine. So remote logs in by itself
// whenever it has to — no cached session yet, the session expired after 12 idle
// hours, or the server refused it — and a person or an agent never has to run
// `remote login` first. Each of these tries once; a login the server refuses is
// reported with its reason, not retried.

// sessionVerbs manage sessions and keys themselves; a failure they hit is theirs
// to report, not a reason to log in behind their back.
var sessionVerbs = map[string]bool{"login": true, "logout": true, "keygen": true, "server": true, "use": true}

// retryAfterRelogin runs a verb and, if the server turned its session away —
// expired, or refused — logs in again and runs it once more. Running it again is
// safe: the server checks the token before it does anything, so the rejected
// request had no effect.
func retryAfterRelogin(verb string, run, relogin func() error, note func(string)) error {
	err := run()
	expired, refused := errors.Is(err, client.ErrTokenExpired), errors.Is(err, client.ErrUnauthorized)
	if !(expired || refused) || sessionVerbs[verb] {
		return err
	}
	if lerr := relogin(); lerr != nil {
		return fmt.Errorf("%w (could not log in again automatically: %v)", err, lerr)
	}
	if expired {
		note("[session had expired; logged in again]")
	} else {
		note("[session was refused; logged in again]")
	}
	return run()
}

func relogin() error {
	_, err := autoLogin()
	return err
}

// autoLogin logs in to the selected server with its identity key and caches the
// session. A session passed in REMOTE_SESSION belongs to the caller, who has to
// renew it; a profile without an identity key needs a person with a shared key.
func autoLogin() (client.Session, error) {
	if os.Getenv("REMOTE_SESSION") != "" {
		return client.Session{}, errors.New("the session comes from REMOTE_SESSION")
	}
	name, srv, cfg, err := currentServer()
	if err != nil {
		return client.Session{}, err
	}
	if srv.Addr == "" {
		return client.Session{}, fmt.Errorf("server %q has no address; run `remote use --addr <host:port>`", name)
	}
	keyFile := cfg.IdentityPath(name)
	if _, err := os.Stat(keyFile); err != nil {
		return client.Session{}, fmt.Errorf("server %q has no identity key; run `remote --server %s keygen` and have the printed public key enrolled", name, name)
	}
	s, err := client.New(srv.Addr).LoginPubkey(keyFile, srv.Hostname)
	if err != nil {
		return client.Session{}, err
	}
	return s, client.SaveSessionBlob(name, s.Encode())
}

// cachedSession decodes a profile's cached session, unless it was minted for
// another address: after `remote use --addr` moves the profile, the old session
// would carry every command to the machine the profile no longer names.
func cachedSession(blob, profileAddr string) (client.Session, bool) {
	if blob == "" {
		return client.Session{}, false
	}
	s, err := client.DecodeSession(blob)
	if err != nil || (profileAddr != "" && s.Addr != profileAddr) {
		return client.Session{}, false
	}
	return s, true
}

var stdin struct {
	once sync.Once
	data []byte
}

// readStdin reads standard input once. A verb run again after logging in gets
// the same bytes, where a second read would find the stream already drained.
func readStdin() []byte {
	stdin.once.Do(func() { stdin.data, _ = io.ReadAll(os.Stdin) })
	return stdin.data
}
