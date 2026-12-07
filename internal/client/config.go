package client

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Server is one machine this hub can drive: where it is, what it should call
// itself, and which credential files belong to it.
//
// Every server gets its OWN identity key. That is the point of keeping them
// apart: a key is only ever presented to the one machine that issued a
// certificate for it, so a compromised server learns nothing that would let it
// impersonate this hub anywhere else, and cannot even correlate this hub with
// the public keys held by other servers.
type Server struct {
	Addr     string `json:"addr"`               // host:port of remoted
	Hostname string `json:"hostname,omitempty"` // expected server hostname (identity check)
	Cwd      string `json:"cwd,omitempty"`      // default working dir for run (else the daemon cwd)
	Identity string `json:"identity,omitempty"` // private key file; empty means the per-server default
}

// Config holds only non-secret connection defaults so `remote login` does not
// need --addr every time. It is safe on disk: it names servers and points at
// files, never holding a key itself.
type Config struct {
	Servers map[string]Server `json:"servers,omitempty"`
}

// remoteDir is ~/.remote, the root for config, per-server keys and sessions.
func remoteDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".remote")
}

// ServerDir is where one server keeps its private key, certificate and session.
func ServerDir(name string) string {
	return filepath.Join(remoteDir(), "servers", name)
}

// DefaultIdentityPathFor is where `remote keygen --server <name>` puts the key
// when the profile does not name one explicitly.
func DefaultIdentityPathFor(name string) string {
	return filepath.Join(ServerDir(name), "id.key")
}

// Resolve looks up the named server. There is deliberately no default: a command
// that does not say which machine it is for must fail rather than guess. The
// guess is harmless only until a second server exists, at which point it
// silently retargets every unqualified command.
func (c Config) Resolve(name string) (string, Server, error) {
	if name == "" {
		return "", Server{}, fmt.Errorf("no server named; pass --server <name>, set REMOTE_SERVER, or use the remote<name> shortcut (`remote server ls` lists them)")
	}
	srv, ok := c.Servers[name]
	if !ok {
		return "", Server{}, fmt.Errorf("unknown server %q; `remote server ls` shows the configured ones", name)
	}
	return name, srv, nil
}

// IdentityPath is the private key file for one server, honouring an explicit
// override and otherwise keeping each server’s key in its own directory.
func (c Config) IdentityPath(name string) string {
	if srv, ok := c.Servers[name]; ok && srv.Identity != "" {
		return srv.Identity
	}
	return DefaultIdentityPathFor(name)
}

func configPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".remote", "config.json")
}

func LoadConfig() Config {
	var c Config
	b, err := os.ReadFile(configPath())
	if err == nil {
		_ = json.Unmarshal(b, &c)
	}
	return c
}

func SaveConfig(c Config) error {
	p := configPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(p, b, 0o600)
}

// sessionCachePath is where an opt-in session cache lives. It holds only the
// short-lived, IP-bound session token — never the client key — so the blast
// radius of it leaking is one revocable, expiring session, not the account.
func sessionCachePath(name string) string {
	return filepath.Join(ServerDir(name), "session")
}

// SaveSessionBlob caches one server's session blob so subsequent calls need no
// env var. Opt-in (login --save): convenient for an agent making many calls, at
// the cost of a 12h token sitting on disk. Caches are per server, so logging
// into a second machine never evicts the first.
func SaveSessionBlob(name, blob string) error {
	p := sessionCachePath(name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(blob), 0o600)
}

// LoadSessionBlob returns a cached blob for one server, or "" if none.
func LoadSessionBlob(name string) string {
	b, err := os.ReadFile(sessionCachePath(name))
	if err != nil {
		return ""
	}
	return string(b)
}

func ClearSessionBlob(name string) { _ = os.Remove(sessionCachePath(name)) }
