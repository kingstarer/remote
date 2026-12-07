package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"remote/internal/proto"
)

func TestCheckCommon(t *testing.T) {
	a := newAuthRegistry(time.Hour, time.Hour)
	now := time.Now()
	ts := strconv.FormatInt(now.Unix(), 10)

	if !a.checkCommon(ts, "n1", now) {
		t.Fatal("valid ts/nonce rejected")
	}
	if a.checkCommon(ts, "n1", now) {
		t.Fatal("replayed nonce accepted")
	}
	if a.checkCommon(ts, "", now) {
		t.Fatal("empty nonce accepted")
	}
	stale := strconv.FormatInt(now.Add(-10*time.Minute).Unix(), 10)
	if a.checkCommon(stale, "n2", now) {
		t.Fatal("stale timestamp accepted")
	}
	future := strconv.FormatInt(now.Add(10*time.Minute).Unix(), 10)
	if a.checkCommon(future, "n3", now) {
		t.Fatal("far-future timestamp accepted")
	}
}

// signedTokenReq builds a token-signed request the way the client does.
func signedTokenReq(method, path string, body []byte, tokenId, ts, nonce string, secret []byte) *http.Request {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.Header.Set(proto.HdrToken, tokenId)
	r.Header.Set(proto.HdrTs, ts)
	r.Header.Set(proto.HdrNonce, nonce)
	r.Header.Set(proto.HdrSig, proto.Sign(secret, method, path, ts, nonce, body))
	return r
}

func TestVerifyToken(t *testing.T) {
	a := newAuthRegistry(time.Hour, 24*time.Hour)
	master := []byte("test-shared-key")
	client := Client{Name: "hub", IP: "192.0.2.135", Key: string(master)}
	mk := func(name string) ([]byte, bool) {
		if name == "hub" {
			return master, true
		}
		return nil, false
	}
	now := time.Now()
	lr := a.login(client, "192.0.2.135", now)
	secret := proto.DeriveTokenSecret(master, lr.TokenId, lr.Salt)
	body := []byte(`{"cmd":"whoami"}`)
	ts := strconv.FormatInt(now.Unix(), 10)

	// Happy path.
	if ae := a.verifyToken(signedTokenReq("POST", "/run", body, lr.TokenId, ts, "a1", secret), body, "192.0.2.135", now, mk); ae != nil {
		t.Fatalf("valid token rejected: %s", ae.code)
	}
	// Replay (same nonce) rejected.
	if ae := a.verifyToken(signedTokenReq("POST", "/run", body, lr.TokenId, ts, "a1", secret), body, "192.0.2.135", now, mk); ae == nil {
		t.Fatal("replay accepted")
	}
	// Wrong source IP rejected (token is IP-bound).
	if ae := a.verifyToken(signedTokenReq("POST", "/run", body, lr.TokenId, ts, "a2", secret), body, "192.0.2.200", now, mk); ae == nil {
		t.Fatal("wrong source IP accepted")
	}
	// Tampered body rejected.
	r := signedTokenReq("POST", "/run", body, lr.TokenId, ts, "a3", secret)
	if ae := a.verifyToken(r, []byte(`{"cmd":"evil"}`), "192.0.2.135", now, mk); ae == nil {
		t.Fatal("tampered body accepted")
	}
	// Wrong signing key rejected.
	if ae := a.verifyToken(signedTokenReq("POST", "/run", body, lr.TokenId, ts, "a4", []byte("wrong")), body, "192.0.2.135", now, mk); ae == nil {
		t.Fatal("wrong key accepted")
	}
	// Unknown token id rejected.
	if ae := a.verifyToken(signedTokenReq("POST", "/run", body, "deadbeef", ts, "a5", secret), body, "192.0.2.135", now, mk); ae == nil {
		t.Fatal("unknown token accepted")
	}
}

func TestTokenIdleExpiry(t *testing.T) {
	a := newAuthRegistry(10*time.Millisecond, time.Hour)
	master := []byte("k")
	mk := func(string) ([]byte, bool) { return master, true }
	now := time.Now()
	lr := a.login(Client{Name: "h", IP: "1.1.1.1", Key: string(master)}, "1.1.1.1", now)
	secret := proto.DeriveTokenSecret(master, lr.TokenId, lr.Salt)
	body := []byte("{}")

	later := now.Add(time.Second) // well past the 10ms idle window
	ts := strconv.FormatInt(later.Unix(), 10)
	ae := a.verifyToken(signedTokenReq("POST", "/run", body, lr.TokenId, ts, "z1", secret), body, "1.1.1.1", later, mk)
	if ae == nil || ae.code != proto.CodeTokenExpired {
		t.Fatalf("expected token_expired, got %v", ae)
	}
}

func TestTokenSlidingWindow(t *testing.T) {
	a := newAuthRegistry(100*time.Millisecond, time.Hour)
	master := []byte("k")
	mk := func(string) ([]byte, bool) { return master, true }
	t0 := time.Now()
	lr := a.login(Client{Name: "h", IP: "1.1.1.1", Key: string(master)}, "1.1.1.1", t0)
	secret := proto.DeriveTokenSecret(master, lr.TokenId, lr.Salt)
	body := []byte("{}")

	// Use it repeatedly within the idle window; each use should slide it forward.
	for i, at := range []time.Duration{80, 160, 240} { // ms; each < 100ms after the prior
		now := t0.Add(at * time.Millisecond)
		ts := strconv.FormatInt(now.Unix(), 10)
		nonce := "s" + strconv.Itoa(i)
		if ae := a.verifyToken(signedTokenReq("POST", "/run", body, lr.TokenId, ts, nonce, secret), body, "1.1.1.1", now, mk); ae != nil {
			t.Fatalf("use %d at +%dms rejected (%s) — sliding window not working", i, at, ae.code)
		}
	}
}
