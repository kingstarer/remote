package client

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveRequiresAnExplicitServer(t *testing.T) {
	c := Config{Servers: map[string]Server{"a": {Addr: "1.1.1.1:1"}, "b": {Addr: "2.2.2.2:2"}}}
	if n, s, err := c.Resolve("b"); err != nil || n != "b" || s.Addr != "2.2.2.2:2" {
		t.Errorf("named server: %q %+v %v", n, s, err)
	}
	// No name must fail even when exactly one server is configured: picking it
	// would work right up until a second one is added, and then silently send
	// commands to the wrong machine.
	if _, _, err := c.Resolve(""); err == nil {
		t.Error("an unnamed server must be an error, never a guess")
	}
	if _, _, err := (Config{Servers: map[string]Server{"only": {Addr: "1.1.1.1:1"}}}).Resolve(""); err == nil {
		t.Error("a single configured server still must not be picked implicitly")
	}
	// A typo must fail loudly rather than fall through to anything.
	if _, _, err := c.Resolve("nope"); err == nil {
		t.Error("unknown server must be an error")
	}
}

// The point of profiles is that two servers never share a private key.
func TestIdentityPathIsPerServerUnlessOverridden(t *testing.T) {
	c := Config{Servers: map[string]Server{
		"a": {Addr: "1.1.1.1:1"},
		"b": {Addr: "2.2.2.2:2"},
		"c": {Addr: "3.3.3.3:3", Identity: `C:\custom\id.key`},
	}}
	pa, pb := c.IdentityPath("a"), c.IdentityPath("b")
	if pa == pb {
		t.Fatalf("servers a and b share one key file: %s", pa)
	}
	if !strings.HasSuffix(pa, filepath.Join("servers", "a", "id.key")) {
		t.Errorf("unexpected key path for a: %s", pa)
	}
	if got := c.IdentityPath("c"); got != `C:\custom\id.key` {
		t.Errorf("explicit identity override ignored: %s", got)
	}
}

// Sessions are cached per server, so logging into a second machine must not
// evict the first one.
func TestSessionCachePathIsPerServer(t *testing.T) {
	if sessionCachePath("a") == sessionCachePath("b") {
		t.Fatal("two servers share one session cache file")
	}
	if !strings.HasSuffix(sessionCachePath("a"), filepath.Join("servers", "a", "session")) {
		t.Errorf("unexpected session path: %s", sessionCachePath("a"))
	}
}
