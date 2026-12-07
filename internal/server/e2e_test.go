package server

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"remote/internal/client"
	"remote/internal/proto"
)

// End-to-end through the real client: certificate login, then a token request
// signed by the identity key. This is the path an agent actually walks, so it
// is worth exercising with both halves wired together.

func TestEndToEndCertClientLogin(t *testing.T) {
	f := newPubkeyFixture(t, func(c *Client) {
		c.IP = "127.0.0.1"
		c.MAC = "00-00-5E-00-53-2A"
	})
	f.srv.arp = newARPCache(time.Minute, func() (map[string]string, error) {
		return map[string]string{"127.0.0.1": "00-00-5E-00-53-2A"}, nil
	})
	keyPath := filepath.Join(t.TempDir(), "id.key")
	if err := os.WriteFile(keyPath, []byte(proto.EncodePrivKey(f.cliPriv)), 0o600); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(f.srv.Handler())
	defer ts.Close()

	c := client.New(strings.TrimPrefix(ts.URL, "http://"))
	s, err := c.LoginPubkey(keyPath, "")
	if err != nil {
		t.Fatalf("LoginPubkey: %v", err)
	}
	if s.TokenId == "" {
		t.Fatal("login returned no token")
	}
	if !c.Whoami(s) {
		t.Fatal("session signed by the identity key was rejected")
	}
	// The cached blob must carry a path, not key material.
	if strings.Contains(s.Encode(), "\"s\"") {
		t.Fatal("certificate session blob carries a secret field")
	}

	// A different identity key on the same machine must not reuse the cert.
	otherPath := filepath.Join(t.TempDir(), "other.key")
	_, otherPriv, err := proto.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherPath, []byte(proto.EncodePrivKey(otherPriv)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.LoginPubkey(otherPath, ""); err == nil {
		t.Fatal("a foreign identity key authenticated with someone else's certificate")
	}
}

// The certificate names a MAC; the source's MAC comes from the ARP table. A
// table that does not know the source must fail the login, not pass it.
func TestEndToEndStrictMACFromTable(t *testing.T) {
	f := newPubkeyFixture(t, func(c *Client) {
		c.IP = "127.0.0.1"
		c.MAC = "00-00-5E-00-53-2A"
	})
	f.srv.arp = newARPCache(time.Minute, func() (map[string]string, error) {
		return map[string]string{}, nil // nothing known about the source
	})
	keyPath := filepath.Join(t.TempDir(), "id.key")
	if err := os.WriteFile(keyPath, []byte(proto.EncodePrivKey(f.cliPriv)), 0o600); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(f.srv.Handler())
	defer ts.Close()

	c := client.New(strings.TrimPrefix(ts.URL, "http://"))
	if _, err := c.LoginPubkey(keyPath, ""); err == nil {
		t.Fatal("strict mode admitted a certificate whose MAC could not be verified")
	}
}
