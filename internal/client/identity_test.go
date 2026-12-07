package client

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"remote/internal/proto"
)

// Client-side identity handling. The properties that matter: the private key is
// created and kept here, replacing it is a deliberate act, and the session blob
// that travels in REMOTE_SESSION (or ~/.remote/session) holds no secret at all.

func TestSaveAndLoadIdentityKey(t *testing.T) {
	p := filepath.Join(t.TempDir(), "id.key")
	pub, err := NewIdentity(p, false)
	if err != nil {
		t.Fatalf("NewIdentity: %v", err)
	}
	priv, err := LoadIdentityKey(p)
	if err != nil {
		t.Fatalf("LoadIdentityKey: %v", err)
	}
	if !bytes.Equal(priv.Public().(ed25519.PublicKey), pub) {
		t.Fatal("loaded key does not match the generated public key")
	}
}

func TestNewIdentityRefusesOverwrite(t *testing.T) {
	p := filepath.Join(t.TempDir(), "id.key")
	pub1, err := NewIdentity(p, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewIdentity(p, false); err == nil {
		t.Fatal("second keygen silently replaced the existing identity")
	}
	priv, err := LoadIdentityKey(p)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(priv.Public().(ed25519.PublicKey), pub1) {
		t.Fatal("refused overwrite still changed the key on disk")
	}
	if _, err := NewIdentity(p, true); err != nil {
		t.Fatalf("--force should replace the key: %v", err)
	}
}

func TestLoadIdentityKeyErrorsAreActionable(t *testing.T) {
	_, err := LoadIdentityKey(filepath.Join(t.TempDir(), "missing.key"))
	if err == nil || !strings.Contains(err.Error(), "keygen") {
		t.Fatalf("missing identity must tell the caller to run keygen, got: %v", err)
	}
	bad := filepath.Join(t.TempDir(), "bad.key")
	if werr := os.WriteFile(bad, []byte("not a key"), 0o600); werr != nil {
		t.Fatal(werr)
	}
	if _, err := LoadIdentityKey(bad); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Fatalf("damaged identity key error is unclear: %v", err)
	}
}

// A certificate session's blob carries a path, not a key: leaking it is
// useless without the file on that machine.
func TestSessionBlobCarriesNoSecret(t *testing.T) {
	s := Session{
		TokenId:   "tok",
		KeyPath:   `C:\Users\someone\.remote\id.key`,
		Addr:      "192.0.2.95:9135",
		Hostname:  "host",
		AbsExpiry: "2026-12-11T10:00:00Z",
	}
	blob := s.Encode()
	raw, err := base64.StdEncoding.DecodeString(blob)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m["s"]; ok {
		t.Fatal("certificate session blob contains a secret field")
	}
	got, err := DecodeSession(blob)
	if err != nil {
		t.Fatal(err)
	}
	if got.TokenId != s.TokenId || got.KeyPath != s.KeyPath || got.Addr != s.Addr {
		t.Fatalf("round trip lost fields: %+v", got)
	}
}

// Requests in a certificate session are signed by the identity key and the
// signature verifies under its public half — that is the whole contract.
func TestSignRequestUsesIdentityKey(t *testing.T) {
	p := filepath.Join(t.TempDir(), "id.key")
	if _, err := NewIdentity(p, false); err != nil {
		t.Fatal(err)
	}
	s := Session{TokenId: "tok-1", KeyPath: p, Addr: "127.0.0.1:1"}
	c := New(s.Addr)
	body := []byte(`{"cmd":"whoami"}`)
	req, err := c.signRequest(s, http.MethodPost, "/run", body)
	if err != nil {
		t.Fatalf("signRequest: %v", err)
	}
	if req.Header.Get(proto.HdrToken) != "tok-1" {
		t.Fatal("token header missing")
	}
	priv, err := LoadIdentityKey(p)
	if err != nil {
		t.Fatal(err)
	}
	ts := req.Header.Get(proto.HdrTs)
	nonce := req.Header.Get(proto.HdrNonce)
	sig := req.Header.Get(proto.HdrSig)
	if !proto.VerifyID(priv.Public().(ed25519.PublicKey), http.MethodPost, "/run", ts, nonce, body, sig) {
		t.Fatal("request signature does not verify under the identity key's public half")
	}
	if proto.VerifyID(priv.Public().(ed25519.PublicKey), http.MethodPost, "/run", ts, nonce, []byte(`{"cmd":"evil"}`), sig) {
		t.Fatal("signature verified for a different body")
	}
}

// A legacy session (Secret set) still signs the old way — the transition keeps
// old hubs working without touching them.
func TestSignRequestLegacyModeUnchanged(t *testing.T) {
	secret := bytes.Repeat([]byte{7}, 32)
	s := Session{
		TokenId: "tok-2",
		Secret:  base64.StdEncoding.EncodeToString(secret),
		Addr:    "127.0.0.1:1",
	}
	c := New(s.Addr)
	body := []byte("{}")
	req, err := c.signRequest(s, http.MethodPost, "/run", body)
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Verify(secret, http.MethodPost, "/run",
		req.Header.Get(proto.HdrTs), req.Header.Get(proto.HdrNonce), body, req.Header.Get(proto.HdrSig)) {
		t.Fatal("legacy HMAC signature no longer verifies")
	}
}

// A login without an identity key fails before any network call, and says why.
func TestLoginPubkeyWithoutIdentity(t *testing.T) {
	c := New("127.0.0.1:1")
	_, err := c.LoginPubkey(filepath.Join(t.TempDir(), "none.key"), "")
	if err == nil || !strings.Contains(err.Error(), "keygen") {
		t.Fatalf("missing identity error is unclear: %v", err)
	}
}

// The login must offer the public half of the key it signs with: that is how
// the server finds the entry that enrolled this machine. Nothing else is sent.
func TestLoginPubkeyOffersThePublicKeyItSignsWith(t *testing.T) {
	var offered string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var lr proto.LoginRequest
		_ = json.NewDecoder(r.Body).Decode(&lr)
		offered = lr.Pubkey
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	p := filepath.Join(t.TempDir(), "id.key")
	pub, err := NewIdentity(p, false)
	if err != nil {
		t.Fatal(err)
	}
	c := New(strings.TrimPrefix(srv.URL, "http://"))
	_, _ = c.LoginPubkey(p, "")
	if want := proto.EncodePubKey(pub); offered != want {
		t.Errorf("offered %q, want the identity public key %q", offered, want)
	}
}

func TestLocalAddressesShape(t *testing.T) {
	for _, line := range LocalAddresses() {
		if fields := strings.Fields(line); len(fields) != 2 {
			t.Errorf("LocalAddresses entry %q is not \"ip mac\"", line)
		}
	}
}
