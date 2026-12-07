package server

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"remote/internal/proto"
)

// Public-key login is the only modern way in: the client signs with a private
// key that never leaves its machine, and the server decides using only the
// public key it was handed at enrollment. Every check in the chain has a test
// here — if one silently degrades to "allow", that is a security bug.

const (
	fixtureIP  = "192.0.2.135"
	fixtureMAC = "00-00-5E-00-53-2A"
)

type pubkeyFixture struct {
	srv      *Server
	cliPub   ed25519.PublicKey
	cliPriv  ed25519.PrivateKey
	arpReads *int32
}

// newPubkeyFixture wires a server with one enrolled client bound to the fixture
// IP and MAC, plus a fake ARP table. mutate may adjust the entry first.
func newPubkeyFixture(t *testing.T, mutate func(*Client)) *pubkeyFixture {
	t.Helper()
	dir := t.TempDir()
	cliPub, cliPriv, err := proto.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	al, err := newAuditLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = al.Close() })

	entry := Client{Name: "ai1", IP: fixtureIP, Pubkey: proto.EncodePubKey(cliPub), MAC: fixtureMAC}
	if mutate != nil {
		mutate(&entry)
	}
	var arpReads int32
	s := &Server{
		cfg: Config{
			MaxBodyBytes: 1 << 20,
			IdleTtlMs:    12 * 3600 * 1000,
			AbsTtlMs:     7 * 24 * 3600 * 1000,
			JobDir:       filepath.Join(dir, "jobs"),
			LogDir:       dir,
			Clients:      []Client{entry},
		},
		auth:      newAuthRegistry(12*time.Hour, 7*24*time.Hour),
		hostname:  "test-host",
		startedAt: time.Now(),
		audit:     al,
		arp: newARPCache(time.Minute, func() (map[string]string, error) {
			atomic.AddInt32(&arpReads, 1)
			return map[string]string{fixtureIP: fixtureMAC}, nil
		}),
		cfgPath: filepath.Join(dir, "config.json"),
	}
	return &pubkeyFixture{srv: s, cliPub: cliPub, cliPriv: cliPriv, arpReads: &arpReads}
}

func (f *pubkeyFixture) loginReqAs(t *testing.T, src string, priv ed25519.PrivateKey, pub ed25519.PublicKey) *http.Request {
	t.Helper()
	body, err := json.Marshal(proto.LoginRequest{Pubkey: proto.EncodePubKey(pub)})
	if err != nil {
		t.Fatal(err)
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce := randHex(8)
	req := httptest.NewRequest(http.MethodPost, "/login", bytes.NewReader(body))
	req.RemoteAddr = src + ":5555"
	req.Header.Set(proto.HdrTs, ts)
	req.Header.Set(proto.HdrNonce, nonce)
	req.Header.Set(proto.HdrSig, proto.SignID(priv, http.MethodPost, "/login", ts, nonce, body))
	return req
}

func (f *pubkeyFixture) doAs(t *testing.T, src string, priv ed25519.PrivateKey, pub ed25519.PublicKey) (*httptest.ResponseRecorder, proto.LoginResponse, proto.ErrorResponse) {
	t.Helper()
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, f.loginReqAs(t, src, priv, pub))
	var lr proto.LoginResponse
	var er proto.ErrorResponse
	if rec.Code == http.StatusOK {
		_ = json.Unmarshal(rec.Body.Bytes(), &lr)
	} else {
		_ = json.Unmarshal(rec.Body.Bytes(), &er)
	}
	return rec, lr, er
}

func (f *pubkeyFixture) do(t *testing.T, src string) (*httptest.ResponseRecorder, proto.LoginResponse, proto.ErrorResponse) {
	t.Helper()
	return f.doAs(t, src, f.cliPriv, f.cliPub)
}

func TestPubkeyLoginHappyPath(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	rec, lr, er := f.do(t, fixtureIP)
	if rec.Code != http.StatusOK {
		t.Fatalf("login rejected: %d %+v", rec.Code, er)
	}
	if lr.TokenId == "" {
		t.Error("no session token issued")
	}
	// No salt: a public-key session derives no shared secret, which is the point.
	if lr.Salt != "" {
		t.Errorf("public-key login returned a salt %q", lr.Salt)
	}
}

// Possessing a key is not authorization; being enrolled is. An unlisted key
// must be refused even though its signature verifies perfectly.
func TestPubkeyLoginRejectsUnenrolledKey(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	otherPub, otherPriv, err := proto.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if rec, _, _ := f.doAs(t, fixtureIP, otherPriv, otherPub); rec.Code == http.StatusOK {
		t.Fatal("a key that was never enrolled logged in")
	}
}

// Offering an enrolled public key proves nothing by itself — the signature has
// to come from the matching private key.
func TestPubkeyLoginRejectsSignatureFromAnotherKey(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	_, otherPriv, err := proto.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if rec, _, _ := f.doAs(t, fixtureIP, otherPriv, f.cliPub); rec.Code == http.StatusOK {
		t.Fatal("a request signed by the wrong private key logged in")
	}
}

func TestPubkeyLoginEnforcesSourceIP(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	if rec, _, _ := f.do(t, "192.0.2.99"); rec.Code == http.StatusOK {
		t.Fatal("login accepted from an address the entry does not admit")
	}
}

func TestPubkeyLoginEnforcesMAC(t *testing.T) {
	f := newPubkeyFixture(t, func(c *Client) { c.MAC = "AA-BB-CC-DD-EE-FF" })
	if rec, _, _ := f.do(t, fixtureIP); rec.Code == http.StatusOK {
		t.Fatal("login accepted with a MAC the entry does not name")
	}
}

// "Not in the ARP table" must never be read as "unbound".
func TestPubkeyLoginRejectsWhenARPHasNoEntry(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	f.srv.arp = newARPCache(time.Minute, func() (map[string]string, error) {
		return map[string]string{}, nil
	})
	if rec, _, _ := f.do(t, fixtureIP); rec.Code == http.StatusOK {
		t.Fatal("login accepted while the source MAC could not be established")
	}
}

func TestPubkeyLoginRejectsDisabledEntry(t *testing.T) {
	f := newPubkeyFixture(t, func(c *Client) { c.Disabled = true })
	if rec, _, _ := f.do(t, fixtureIP); rec.Code == http.StatusOK {
		t.Fatal("a disabled client logged in")
	}
}

func TestPubkeyLoginRejectsDeniedSource(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	f.srv.cfg.DenyIPs = []string{fixtureIP}
	if rec, _, _ := f.do(t, fixtureIP); rec.Code == http.StatusOK {
		t.Fatal("the denylist did not win over an enrolled client")
	}
}

// With the policy on, an entry carrying no MAC is refused and told so verbatim,
// because only the operator can fix it.
func TestRequireMACRefusesEntryWithoutMAC(t *testing.T) {
	f := newPubkeyFixture(t, func(c *Client) { c.MAC = "" })
	f.srv.cfg.RequireMAC = true
	rec, _, er := f.do(t, fixtureIP)
	if rec.Code == http.StatusOK {
		t.Fatal("a MAC-less entry logged in while the policy demands one")
	}
	if er.Code != proto.CodeMACRequired {
		t.Errorf("code = %q, want %q", er.Code, proto.CodeMACRequired)
	}
}
