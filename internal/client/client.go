package client

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"remote/internal/proto"
)

// Session is the opaque per-session state the client carries between
// invocations. It is serialized to base64 and passed in the REMOTE_SESSION
// environment variable (or cached by `login --save`).
//
// Exactly one signing mode is set. A legacy session carries Secret, the
// derived token secret. A certificate session carries only KeyPath — the path
// to the identity key — so the blob itself holds no secret at all: it is
// useless to anyone who cannot read that file on this machine.
type Session struct {
	TokenId   string `json:"t"`
	Secret    string `json:"s,omitempty"` // legacy: base64 of the derived token secret
	KeyPath   string `json:"k,omitempty"` // certificate sessions: identity key file
	Addr      string `json:"a"`
	Hostname  string `json:"h"`
	AbsExpiry string `json:"x"`
}

func (s Session) Encode() string {
	b, _ := json.Marshal(s)
	return base64.StdEncoding.EncodeToString(b)
}

func DecodeSession(blob string) (Session, error) {
	var s Session
	b, err := base64.StdEncoding.DecodeString(blob)
	if err != nil {
		return s, fmt.Errorf("REMOTE_SESSION is not valid base64")
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("REMOTE_SESSION is corrupt")
	}
	return s, nil
}

// Client talks to one remoted instance.
type Client struct {
	addr string
	hc   *http.Client
}

func New(addr string) *Client {
	return &Client{
		addr: addr,
		hc:   &http.Client{Timeout: 0}, // per-request timeouts set by caller
	}
}

// ErrTokenExpired is returned when the server rejects a token as expired, so the
// caller can surface the re-login instruction (and set a distinct exit code).
var ErrTokenExpired = fmt.Errorf("session token expired")

// ErrUnauthorized is a token request the server refused without saying why, as it
// always does so probes learn nothing: a session it no longer has, a source IP
// that changed, a clock minutes off. Logging in again settles the first; for the
// others the login is refused as well, and that says so.
var ErrUnauthorized = fmt.Errorf("unauthorized")

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// buildRequest attaches the signed headers to a request. path must be the
// RequestURI (path plus raw query) so the signature covers query parameters.
// sign receives the timestamp and nonce it must cover; the body enters the
// signature only through its digest (see proto.Canonical), which is what lets a
// file be signed before it is sent.
func (c *Client) buildRequest(method, path string, body io.Reader, tokenId string, sign func(ts, nonce string) string) (*http.Request, error) {
	req, err := http.NewRequest(method, "http://"+c.addr+path, body)
	if err != nil {
		return nil, err
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce := randHex(16)
	req.Header.Set(proto.HdrTs, ts)
	req.Header.Set(proto.HdrNonce, nonce)
	req.Header.Set(proto.HdrSig, sign(ts, nonce))
	req.Header.Set(proto.HdrVer, proto.ProtoVersion)
	if tokenId != "" {
		req.Header.Set(proto.HdrToken, tokenId)
	}
	req.Header.Set("Content-Type", "application/json")
	return req, nil
}

// signedRequest builds and signs a request with the given key.
func (c *Client) signedRequest(method, path string, body []byte, key []byte, tokenId string) (*http.Request, error) {
	sum := proto.BodySum(body)
	return c.buildRequest(method, path, bytes.NewReader(body), tokenId, func(ts, nonce string) string {
		return proto.SignSum(key, method, path, ts, nonce, sum)
	})
}

// signedRequestID is signedRequest with the client's own Ed25519 key.
func (c *Client) signedRequestID(method, path string, body []byte, priv ed25519.PrivateKey, tokenId string) (*http.Request, error) {
	sum := proto.BodySum(body)
	return c.buildRequest(method, path, bytes.NewReader(body), tokenId, func(ts, nonce string) string {
		return proto.SignIDSum(priv, method, path, ts, nonce, sum)
	})
}

// signRequest signs with whatever the session carries: the derived secret for
// a legacy session, or this machine's identity key for a certificate session.
func (c *Client) signRequest(s Session, method, path string, body []byte) (*http.Request, error) {
	return c.signRequestSum(s, method, path, bytes.NewReader(body), proto.BodySum(body))
}

// signRequestSum is signRequest for a body given as a reader plus its digest,
// so a file can be sent without first being read into memory.
func (c *Client) signRequestSum(s Session, method, path string, body io.Reader, sum string) (*http.Request, error) {
	if s.Secret != "" {
		secret, err := base64.StdEncoding.DecodeString(s.Secret)
		if err != nil {
			return nil, fmt.Errorf("bad session secret")
		}
		return c.buildRequest(method, path, body, s.TokenId, func(ts, nonce string) string {
			return proto.SignSum(secret, method, path, ts, nonce, sum)
		})
	}
	priv, err := LoadIdentityKey(s.KeyPath)
	if err != nil {
		return nil, err
	}
	return c.buildRequest(method, path, body, s.TokenId, func(ts, nonce string) string {
		return proto.SignIDSum(priv, method, path, ts, nonce, sum)
	})
}

// mergeTrailers folds a response's trailers into its headers, so callers read a
// value sent after the body exactly like one sent before it. The download
// endpoint hashes while streaming and cannot know the digest any earlier, and a
// caller that only looked at headers would see nothing and skip verification.
func mergeTrailers(h, trailers http.Header) {
	for k, v := range trailers {
		h[k] = v
	}
}

// doToken performs a token-signed request against a live session and returns the
// response body (for 2xx). Non-2xx is mapped to an error by statusError.
func (c *Client) doToken(s Session, method, path string, body []byte, timeout time.Duration) ([]byte, http.Header, error) {
	req, err := c.signRequest(s, method, path, body)
	if err != nil {
		return nil, nil, err
	}
	c.hc.Timeout = timeout
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	rb, err := readBody(resp)
	if err != nil {
		return nil, nil, err
	}
	// A digest sent after the body arrives as a trailer, which net/http only
	// fills in once the body has been read. Fold it into the header map so a
	// caller verifies the download the same way whichever half sent the digest.
	mergeTrailers(resp.Header, resp.Trailer)
	if resp.StatusCode/100 == 2 {
		return rb, resp.Header, nil
	}
	return nil, resp.Header, statusError(resp, rb)
}

// statusError maps a non-2xx reply to the error callers act on: an expired token
// becomes ErrTokenExpired, a paused server says re-login will not help, and
// anything else carries the server's message (or the HTTP status without one).
func statusError(resp *http.Response, rb []byte) error {
	var er proto.ErrorResponse
	_ = json.Unmarshal(rb, &er)
	if er.Code == proto.CodeTokenExpired {
		return ErrTokenExpired
	}
	if er.Code == proto.CodeUnauthorized {
		return ErrUnauthorized
	}
	if er.Code == proto.CodePaused {
		// Distinct from unauthorized on purpose: re-logging in would not help,
		// the operator simply is not accepting new work right now.
		return fmt.Errorf("server is paused by its operator (code=%s) — not accepting new work; retry later, re-login will not help", proto.CodePaused)
	}
	msg := er.Error
	if msg == "" {
		msg = resp.Status
	}
	return fmt.Errorf("%s", msg)
}

// Ping fetches server identity (unauthenticated — used to confirm we are talking
// to the expected machine before anything sensitive happens).
func (c *Client) Ping() (proto.PingResponse, error) {
	var pr proto.PingResponse
	c.hc.Timeout = 5 * time.Second
	resp, err := c.hc.Get("http://" + c.addr + "/ping")
	if err != nil {
		return pr, err
	}
	defer resp.Body.Close()
	rb, err := readBody(resp)
	if err != nil {
		return proto.PingResponse{}, err
	}
	if resp.StatusCode != 200 {
		return pr, fmt.Errorf("ping: %s", resp.Status)
	}
	return pr, json.Unmarshal(rb, &pr)
}

// Login signs /login with the shared key (legacy mode) and returns a
// ready-to-use Session.
func (c *Client) Login(sharedKey []byte, expectHost string) (Session, error) {
	var s Session
	req, err := c.signedRequest(http.MethodPost, "/login", []byte("{}"), sharedKey, "")
	if err != nil {
		return s, err
	}
	c.hc.Timeout = 10 * time.Second
	resp, err := c.hc.Do(req)
	if err != nil {
		return s, err
	}
	defer resp.Body.Close()
	rb, err := readBody(resp)
	if err != nil {
		return Session{}, err
	}
	if resp.StatusCode != 200 {
		var er proto.ErrorResponse
		_ = json.Unmarshal(rb, &er)
		if er.Error != "" {
			return s, fmt.Errorf("login rejected: %s", er.Error)
		}
		return s, fmt.Errorf("login rejected: %s", resp.Status)
	}
	var lr proto.LoginResponse
	if err := json.Unmarshal(rb, &lr); err != nil {
		return s, err
	}
	if expectHost != "" && lr.Hostname != "" && !equalFold(lr.Hostname, expectHost) {
		return s, fmt.Errorf("hostname mismatch: server says %q, expected %q — refusing", lr.Hostname, expectHost)
	}
	secret := proto.DeriveTokenSecret(sharedKey, lr.TokenId, lr.Salt)
	return Session{
		TokenId:   lr.TokenId,
		Secret:    base64.StdEncoding.EncodeToString(secret),
		Addr:      c.addr,
		Hostname:  lr.Hostname,
		AbsExpiry: lr.AbsExpiry,
	}, nil
}

// LoginPubkey authenticates with this machine's identity key, the way SSH does:
// the request offers the public half and is signed with the private half, which
// never leaves this machine and the server has never seen. The server looks the
// public key up among its enrolled clients — nothing has to be issued back here
// and stored.
//
// keyPath may be "" for the default identity file; the returned session stores
// the path (never the key) so later invocations can sign again.
func (c *Client) LoginPubkey(keyPath, expectHost string) (Session, error) {
	var s Session
	priv, err := LoadIdentityKey(keyPath)
	if err != nil {
		return s, err
	}
	body, err := json.Marshal(proto.LoginRequest{Pubkey: PubkeyOf(priv)})
	if err != nil {
		return s, err
	}
	req, err := c.signedRequestID(http.MethodPost, "/login", body, priv, "")
	if err != nil {
		return s, err
	}
	c.hc.Timeout = 10 * time.Second
	resp, err := c.hc.Do(req)
	if err != nil {
		return s, err
	}
	defer resp.Body.Close()
	rb, err := readBody(resp)
	if err != nil {
		return Session{}, err
	}
	if resp.StatusCode != 200 {
		var er proto.ErrorResponse
		_ = json.Unmarshal(rb, &er)
		if er.Error != "" {
			return s, fmt.Errorf("login rejected: %s", er.Error)
		}
		return s, fmt.Errorf("login rejected: %s", resp.Status)
	}
	var lr proto.LoginResponse
	if err := json.Unmarshal(rb, &lr); err != nil {
		return s, err
	}
	if expectHost != "" && lr.Hostname != "" && !equalFold(lr.Hostname, expectHost) {
		return s, fmt.Errorf("hostname mismatch: server says %q, expected %q — refusing", lr.Hostname, expectHost)
	}
	if keyPath == "" {
		keyPath = defaultIdentityPath()
	}
	return Session{
		TokenId:   lr.TokenId,
		KeyPath:   keyPath,
		Addr:      c.addr,
		Hostname:  lr.Hostname,
		AbsExpiry: lr.AbsExpiry,
	}, nil
}

func equalFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if 'A' <= ca && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if 'A' <= cb && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}
