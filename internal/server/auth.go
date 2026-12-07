package server

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"remote/internal/proto"
)

// session is a live token issued by /login. Exactly one verification mode is
// active: a legacy session carries salt (its secret is derived from the
// client's shared key), a certificate session carries pubkey (requests are
// verified with Ed25519 against the client's own public key).
type session struct {
	id         string
	clientName string
	salt       string
	pubkey     []byte // certificate sessions: the client's Ed25519 public key
	srcIP      string
	created    time.Time
	lastUsed   time.Time
}

// holderOf reports which registered client a session belongs to, and where it
// connects from. Locks record this so "who holds it?" answers with a machine
// name instead of an opaque token prefix.
func (a *authRegistry) holderOf(tokenId string) (client, srcIP string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if s := a.sessions[tokenId]; s != nil {
		return s.clientName, s.srcIP
	}
	return "", ""
}

// sessionState is the serializable form of a session (for restart persistence).
type sessionState struct {
	ID         string    `json:"id"`
	ClientName string    `json:"clientName"`
	Salt       string    `json:"salt,omitempty"`
	Pubkey     string    `json:"pubkey,omitempty"` // base64, certificate sessions
	SrcIP      string    `json:"srcIP"`
	Created    time.Time `json:"created"`
	LastUsed   time.Time `json:"lastUsed"`
}

func (a *authRegistry) export() []sessionState {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]sessionState, 0, len(a.sessions))
	for _, s := range a.sessions {
		out = append(out, sessionState{s.id, s.clientName, s.salt, b64(s.pubkey), s.srcIP, s.created, s.lastUsed})
	}
	return out
}

func (a *authRegistry) importSessions(in []sessionState) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, ss := range in {
		var pub []byte
		if ss.Pubkey != "" {
			pub, _ = base64.StdEncoding.DecodeString(ss.Pubkey)
		}
		a.sessions[ss.ID] = &session{
			id: ss.ID, clientName: ss.ClientName, salt: ss.Salt, pubkey: pub,
			srcIP: ss.SrcIP, created: ss.Created, lastUsed: ss.LastUsed,
		}
	}
}

// authError distinguishes the one case the client must react to (expired token)
// from every other failure, which are collapsed into an opaque unauthorized.
type authError struct {
	code string // proto.CodeTokenExpired or proto.CodeUnauthorized
}

func (e *authError) Error() string { return e.code }

// authRegistry holds sessions and the replay-nonce set. All access is guarded
// by one mutex; the request rate here is tiny (one operator's agent), so a
// single lock is simpler than sharding and never contends meaningfully.
type authRegistry struct {
	mu       sync.Mutex
	sessions map[string]*session
	nonces   map[string]time.Time // nonce -> first-seen, pruned by TTL
	idleTtl  time.Duration
	absTtl   time.Duration
}

func newAuthRegistry(idleTtl, absTtl time.Duration) *authRegistry {
	return &authRegistry{
		sessions: map[string]*session{},
		nonces:   map[string]time.Time{},
		idleTtl:  idleTtl,
		absTtl:   absTtl,
	}
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// clientIP extracts the peer address without the port. RemoteAddr is set by the
// stdlib from the actual TCP peer, so it cannot be spoofed by a header.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// checkCommon validates the pieces every signed request shares: timestamp skew
// and nonce freshness. It records the nonce on success. Returns false on any
// problem (caller maps that to opaque unauthorized).
func (a *authRegistry) checkCommon(ts, nonce string, now time.Time) bool {
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return false
	}
	delta := now.Unix() - sec
	if delta < -proto.SkewSeconds || delta > proto.SkewSeconds {
		return false
	}
	if nonce == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneNoncesLocked(now)
	if _, seen := a.nonces[nonce]; seen {
		return false
	}
	a.nonces[nonce] = now
	return true
}

func (a *authRegistry) pruneNoncesLocked(now time.Time) {
	cutoff := now.Add(-(proto.SkewSeconds + 5) * time.Second)
	for k, t := range a.nonces {
		if t.Before(cutoff) {
			delete(a.nonces, k)
		}
	}
}

// login creates a legacy session after the caller's /login signature has been
// verified against the matching client's shared key.
func (a *authRegistry) login(c Client, srcIP string, now time.Time) proto.LoginResponse {
	return a.issue(c, srcIP, now, nil)
}

// loginPubkey creates a public-key session. The session remembers the client's
// public key, so every later request is verified with Ed25519 — the server
// still holds no secret that could impersonate this client.
func (a *authRegistry) loginPubkey(c Client, srcIP string, now time.Time, pubkey []byte) proto.LoginResponse {
	return a.issue(c, srcIP, now, pubkey)
}

func (a *authRegistry) issue(c Client, srcIP string, now time.Time, pubkey []byte) proto.LoginResponse {
	s := &session{
		id:         randHex(16),
		clientName: c.Name,
		pubkey:     pubkey,
		srcIP:      srcIP,
		created:    now,
		lastUsed:   now,
	}
	if len(pubkey) == 0 {
		s.salt = randHex(16) // legacy sessions derive their secret from a salt
	}
	a.mu.Lock()
	a.sessions[s.id] = s
	a.mu.Unlock()
	return proto.LoginResponse{
		TokenId:   s.id,
		Salt:      s.salt,
		IdleTtlMs: a.idleTtl.Milliseconds(),
		AbsExpiry: s.created.Add(a.absTtl).Format(time.RFC3339),
	}
}

func (a *authRegistry) logout(tokenId string) {
	a.mu.Lock()
	delete(a.sessions, tokenId)
	a.mu.Unlock()
}

// verifyToken validates a token-signed request. On success it slides the idle
// window forward. legacyKeyFor resolves a client's shared key by name; it is
// consulted only for legacy sessions (certificate sessions verify against the
// public key carried in the session itself).
func (a *authRegistry) verifyToken(
	r *http.Request, body []byte, srcIP string, now time.Time,
	legacyKeyFor func(clientName string) ([]byte, bool),
) *authError {
	return a.verifyTokenSum(r, proto.BodySum(body), srcIP, now, legacyKeyFor)
}

// verifyTokenSum is verifyToken given the body's digest instead of the body, so
// a streamed upload can be authenticated before its body is read. The signature
// then vouches for the digest only: the caller must hold the bytes it goes on to
// receive to that same digest before acting on them.
func (a *authRegistry) verifyTokenSum(
	r *http.Request, sum string, srcIP string, now time.Time,
	legacyKeyFor func(clientName string) ([]byte, bool),
) *authError {
	tokenId := r.Header.Get(proto.HdrToken)
	ts := r.Header.Get(proto.HdrTs)
	nonce := r.Header.Get(proto.HdrNonce)
	sig := r.Header.Get(proto.HdrSig)
	if tokenId == "" || sig == "" {
		return &authError{proto.CodeUnauthorized}
	}

	a.mu.Lock()
	s := a.sessions[tokenId]
	a.mu.Unlock()
	if s == nil {
		return &authError{proto.CodeUnauthorized}
	}

	// Bind the token to the source IP it was issued to. A token exfiltrated to
	// any other machine is dead on arrival.
	if s.srcIP != srcIP {
		return &authError{proto.CodeUnauthorized}
	}

	// Expiry: sliding idle window plus an absolute cap.
	if now.Sub(s.lastUsed) > a.idleTtl || now.Sub(s.created) > a.absTtl {
		a.logout(tokenId)
		return &authError{proto.CodeTokenExpired}
	}

	if !a.checkCommon(ts, nonce, now) {
		return &authError{proto.CodeUnauthorized}
	}

	if len(s.pubkey) > 0 {
		// Certificate session: the client signs with a private key that exists
		// only on its own machine. Even a full server compromise cannot forge
		// this signature.
		if !proto.VerifyIDSum(s.pubkey, r.Method, r.URL.RequestURI(), ts, nonce, sum, sig) {
			return &authError{proto.CodeUnauthorized}
		}
	} else {
		master, ok := legacyKeyFor(s.clientName)
		if !ok {
			return &authError{proto.CodeUnauthorized}
		}
		secret := proto.DeriveTokenSecret(master, s.id, s.salt)
		if !proto.VerifySum(secret, r.Method, r.URL.RequestURI(), ts, nonce, sum, sig) {
			return &authError{proto.CodeUnauthorized}
		}
	}

	// Success: slide the window.
	a.mu.Lock()
	if cur := a.sessions[tokenId]; cur != nil {
		cur.lastUsed = now
	}
	a.mu.Unlock()
	return nil
}

// b64 is a small helper for callers that need to hand raw bytes to logs/tests.
func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }
