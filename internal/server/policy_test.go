package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"remote/internal/proto"
)

// The two policy switches tighten an existing server without changing its
// plumbing: requirePubkey closes the legacy path, requireMac refuses a
// certificate that carries no MAC. Both are read through the same hot-reload as
// everything else, so setting the field on the running server is exactly what
// `remoted cert require on` does on disk.
//
// The failures that a client can act on are reported verbatim (cert_required /
// mac_required); everything else keeps the server's opaque-denial rule.

// legacyLogin performs a shared-key login for the given client entry.
func legacyLogin(t *testing.T, f *pubkeyFixture, name, secret, src string) (*httptest.ResponseRecorder, proto.ErrorResponse) {
	t.Helper()
	cs := f.srv.cfg.Clients
	cs = append(cs, Client{Name: name, IP: src, Key: secret})
	f.srv.cfg.Clients = cs

	body := []byte("{}")
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce := randHex(8)
	req := httptest.NewRequest(http.MethodPost, "/login", bytes.NewReader(body))
	req.RemoteAddr = src + ":5555"
	req.Header.Set(proto.HdrTs, ts)
	req.Header.Set(proto.HdrNonce, nonce)
	req.Header.Set(proto.HdrSig, proto.Sign([]byte(secret), http.MethodPost, "/login", ts, nonce, body))
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, req)
	var er proto.ErrorResponse
	if rec.Code != http.StatusOK {
		_ = json.Unmarshal(rec.Body.Bytes(), &er)
	}
	return rec, er
}

func TestRequirePubkeyRefusesLegacyLogin(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	f.srv.cfg.RequirePubkey = true
	rec, er := legacyLogin(t, f, "old-hub", "legacy-shared-secret", "192.0.2.200")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("legacy login accepted while requirePubkey is on: %d", rec.Code)
	}
	if er.Code != proto.CodePubkeyRequired {
		t.Fatalf("code = %q, want %q (the client must learn it needs a certificate)", er.Code, proto.CodePubkeyRequired)
	}
}

func TestRequirePubkeyStillAdmitsCertificates(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	f.srv.cfg.RequirePubkey = true
	rec, _, er := f.do(t, "192.0.2.135")
	if rec.Code != http.StatusOK {
		t.Fatalf("certificate login rejected under requirePubkey: %d %+v", rec.Code, er)
	}
}

func TestRequirePubkeyOffKeepsLegacyWorking(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	rec, _ := legacyLogin(t, f, "old-hub", "legacy-shared-secret", "192.0.2.200")
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy login rejected while requirePubkey is off: %d", rec.Code)
	}
}

func TestRequireMACRefusesCertificateWithoutMAC(t *testing.T) {
	f := newPubkeyFixture(t, func(c *Client) { c.MAC = "" })
	f.srv.cfg.RequireMAC = true
	rec, _, er := f.do(t, "192.0.2.135")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("certificate without a MAC accepted under requireMac: %d", rec.Code)
	}
	if er.Code != proto.CodeMACRequired {
		t.Fatalf("code = %q, want %q (the operator needs to know to reissue with --mac)", er.Code, proto.CodeMACRequired)
	}
}

func TestRequireMACAdmitsCertificateWithMatchingMAC(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	f.srv.cfg.RequireMAC = true
	rec, _, er := f.do(t, "192.0.2.135")
	if rec.Code != http.StatusOK {
		t.Fatalf("MAC-bound certificate rejected under requireMac: %d %+v", rec.Code, er)
	}
}

func TestRequireMACOffAdmitsCertificateWithoutMAC(t *testing.T) {
	f := newPubkeyFixture(t, func(c *Client) { c.MAC = "" })
	rec, _, er := f.do(t, "192.0.2.135")
	if rec.Code != http.StatusOK {
		t.Fatalf("unbound certificate rejected while requireMac is off: %d %+v", rec.Code, er)
	}
}

// The switches are read through the config hot-reload, so writing config.json
// (which is all `remoted cert require on` does) must take effect on the running
// daemon without a restart.
func TestPolicyHotReloadsFromConfig(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	// A legacy client exists and works right now.
	if rec, _ := legacyLogin(t, f, "old-hub", "legacy-shared-secret", "192.0.2.200"); rec.Code != http.StatusOK {
		t.Fatalf("legacy login should work before the policy flips: %d", rec.Code)
	}

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	blob, err := json.Marshal(Config{
		Listen:        "0.0.0.0:9135",
		Clients:       f.srv.cfg.Clients,
		RequirePubkey: true,
		MaxBodyBytes:  1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, blob, 0o600); err != nil {
		t.Fatal(err)
	}
	f.srv.cfgPath = cfgPath
	f.srv.cfgMtime = time.Time{}  // force the mtime comparison to say "changed"
	f.srv.cfgStatAt = time.Time{} // and the throttled stat to run now

	rec, er := legacyLogin(t, f, "old-hub2", "legacy-shared-secret", "192.0.2.201")
	if rec.Code != http.StatusUnauthorized || er.Code != proto.CodePubkeyRequired {
		t.Fatalf("hot-reloaded requirePubkey did not take effect: %d code=%q", rec.Code, er.Code)
	}
}

// A legacy entry is untouched by the switches — they change what is accepted,
// never the stored credential (so flipping back does not lock anyone out).
func TestPolicySwitchesDoNotRewriteEntries(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	before := f.srv.cfg.Clients[0]
	f.srv.cfg.RequirePubkey = true
	f.srv.cfg.RequireMAC = true
	after := f.srv.cfg.Clients[0]
	if before != after {
		t.Fatalf("policy switch mutated the client entry: %+v -> %+v", before, after)
	}
}

// The stat behind the hot reload is throttled: one request asks for the config
// several times, and each stat costs on the order of 200µs on Windows. What must
// not change is that a write still lands once the window has passed.
func TestConfigReloadIsThrottled(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	write := func(key string) {
		t.Helper()
		blob, err := json.Marshal(Config{Clients: []Client{{Key: key}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, blob, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("old")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	al, err := newAuditLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = al.Close() })
	s := &Server{cfgPath: path, cfgMtime: fi.ModTime(), cfgStatAt: time.Now(), audit: al}
	s.cfg.Clients = []Client{{Key: "old"}}

	// A write inside the window is not picked up yet — that is the throttle.
	write("new")
	newer := fi.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(path, newer, newer); err != nil {
		t.Fatal(err)
	}
	if got := s.liveClients(); len(got) != 1 || got[0].Key != "old" {
		t.Fatalf("config reloaded inside the throttle window: %+v", got)
	}

	// Past the window it lands.
	s.cfgStatAt = time.Now().Add(-2 * cfgStatInterval)
	if got := s.liveClients(); len(got) != 1 || got[0].Key != "new" {
		t.Fatalf("config not reloaded after the window: %+v", got)
	}
}
