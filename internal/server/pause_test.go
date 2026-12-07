package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"remote/internal/proto"
)

// Pause stops the daemon accepting NEW work without touching what is already
// running (unlike stop, which ends the process and its jobs). The rules that
// matter: authenticated calls are refused with a distinct 503 + code "paused"
// so a caller can tell "come back later" from "you are not authorized"; liveness
// and session-hygiene endpoints stay reachable; and the pause state must not
// leak to callers who have not authenticated.

// signedSessionReq builds a token-signed request for the fixture's client.
func (f *pubkeyFixture) signedSessionReq(t *testing.T, lr proto.LoginResponse, method, path string, body []byte) *http.Request {
	t.Helper()
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce := randHex(8)
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.RemoteAddr = "192.0.2.135:5555"
	req.Header.Set(proto.HdrToken, lr.TokenId)
	req.Header.Set(proto.HdrTs, ts)
	req.Header.Set(proto.HdrNonce, nonce)
	req.Header.Set(proto.HdrSig, proto.SignID(f.cliPriv, method, path, ts, nonce, body))
	return req
}

func TestPausedRejectsLogin(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	f.srv.cfg.Paused = true
	rec, _, er := f.do(t, "192.0.2.135")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("paused server accepted a login: %d", rec.Code)
	}
	if er.Code != proto.CodePaused {
		t.Fatalf("want code %q, got %q (%s)", proto.CodePaused, er.Code, er.Error)
	}
}

func TestPausedRejectsWorkButAllowsSessionHygiene(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	// Log in first, then pause: the session stays valid, new work does not.
	rec, lr, er := f.do(t, "192.0.2.135")
	if rec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %+v", rec.Code, er)
	}
	f.srv.cfg.Paused = true

	cases := []struct {
		method, path string
		wantStatus   int
	}{
		{http.MethodPost, "/run", http.StatusServiceUnavailable},
		{http.MethodPost, "/fs/ls", http.StatusServiceUnavailable},
		{http.MethodPost, "/fs/grep", http.StatusServiceUnavailable},
		{http.MethodPost, "/lock", http.StatusServiceUnavailable},
		{http.MethodGet, "/jobs/x", http.StatusServiceUnavailable},
		{http.MethodGet, "/whoami", http.StatusOK},
		{http.MethodPost, "/logout", http.StatusOK},
	}
	for _, c := range cases {
		body := []byte("{}")
		req := f.signedSessionReq(t, lr, c.method, c.path, body)
		w := httptest.NewRecorder()
		f.srv.Handler().ServeHTTP(w, req)
		if w.Code != c.wantStatus {
			t.Errorf("%s %s = %d, want %d (%s)", c.method, c.path, w.Code, c.wantStatus, w.Body.String())
		}
		if c.wantStatus == http.StatusServiceUnavailable {
			var er proto.ErrorResponse
			_ = json.Unmarshal(w.Body.Bytes(), &er)
			if er.Code != proto.CodePaused {
				t.Errorf("%s %s: code = %q, want %q", c.method, c.path, er.Code, proto.CodePaused)
			}
		}
	}
}

func TestPausedAllowsPing(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	f.srv.cfg.Paused = true
	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	req.RemoteAddr = "192.0.2.135:5555"
	w := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("ping must stay reachable while paused, got %d", w.Code)
	}
}

// A caller who has not authenticated must not learn that the server is paused:
// the failure has to stay the same opaque 401.
func TestPausedDoesNotLeakToUnauthenticated(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	f.srv.cfg.Paused = true
	req := httptest.NewRequest(http.MethodPost, "/fs/ls", bytes.NewReader([]byte("{}")))
	req.RemoteAddr = "192.0.2.135:5555"
	w := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated request while paused = %d, want 401", w.Code)
	}
	var er proto.ErrorResponse
	_ = json.Unmarshal(w.Body.Bytes(), &er)
	if er.Code == proto.CodePaused {
		t.Fatal("paused state leaked to an unauthenticated caller")
	}
}

func TestResumeRestoresService(t *testing.T) {
	f := newPubkeyFixture(t, nil)
	f.srv.cfg.Paused = true
	if _, _, er := f.do(t, "192.0.2.135"); er.Code != proto.CodePaused {
		t.Fatalf("expected paused, got %+v", er)
	}
	f.srv.cfg.Paused = false
	rec, _, er := f.do(t, "192.0.2.135")
	if rec.Code != http.StatusOK {
		t.Fatalf("resume did not restore service: %d %+v", rec.Code, er)
	}
}

func TestPausedConfigRoundTrip(t *testing.T) {
	cfg := Config{Paused: true}
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var got Config
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if !got.Paused {
		t.Fatal("paused flag lost in config round trip")
	}
	// Not paused must stay out of the file (older daemons ignore unknown keys,
	// but a clean config is easier to read).
	empty, _ := json.Marshal(Config{})
	if bytes.Contains(empty, []byte("paused")) {
		t.Fatalf("zero-value config writes a paused key: %s", empty)
	}
}

// `pause <name>` is the per-client form: it reuses the existing disable flag,
// so only that machine is cut off and everything else keeps working.
func TestPauseByNameAffectsOnlyThatClient(t *testing.T) {
	dd := t.TempDir()
	if err := SaveConfig(ConfigPath(dd), DefaultConfig(dd)); err != nil {
		t.Fatal(err)
	}
	cfg, _ := LoadConfig(ConfigPath(dd))
	cfg.Clients = []Client{
		{Name: "ai1", IP: "192.0.2.135", Key: "k1"},
		{Name: "ai2", IP: "192.0.2.137", Key: "k2"},
	}
	if err := SaveConfig(ConfigPath(dd), cfg); err != nil {
		t.Fatal(err)
	}

	// The CLI helper writes through the same config path the daemon reloads.
	if err := SetClientPaused("ai1", true, dd); err != nil {
		t.Fatalf("SetClientPaused: %v", err)
	}
	got, _ := LoadConfig(ConfigPath(dd))
	if !got.Clients[0].Disabled {
		t.Fatal("named pause did not disable that client")
	}
	if got.Clients[1].Disabled {
		t.Fatal("named pause disabled an unrelated client")
	}
	if got.Paused {
		t.Fatal("named pause must not pause the whole server")
	}

	if err := SetClientPaused("ai1", false, dd); err != nil {
		t.Fatal(err)
	}
	got, _ = LoadConfig(ConfigPath(dd))
	if got.Clients[0].Disabled {
		t.Fatal("resume did not re-enable the client")
	}
}

func TestSetPausedWritesConfig(t *testing.T) {
	dd := t.TempDir()
	if err := SaveConfig(ConfigPath(dd), DefaultConfig(dd)); err != nil {
		t.Fatal(err)
	}
	if err := SetPaused(true, dd); err != nil {
		t.Fatalf("SetPaused: %v", err)
	}
	got, _ := LoadConfig(ConfigPath(dd))
	if !got.Paused {
		t.Fatal("global pause not persisted")
	}
	if err := SetPaused(false, dd); err != nil {
		t.Fatal(err)
	}
	got, _ = LoadConfig(ConfigPath(dd))
	if got.Paused {
		t.Fatal("resume not persisted")
	}
}
