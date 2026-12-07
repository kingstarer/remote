package server

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"remote/internal/proto"
)

// Version is stamped into /ping; sourced from proto so client and server match.
const Version = proto.Version

// BuildLine identifies this daemon build (commit + build time), so a client can
// tell a redeployed remoted from a stale one instead of seeing the same "0.1.0".
func BuildLine() string { return proto.ReadBuildInfo().String() }

// Server wires config, auth state and the audit log into an http.Handler.
type Server struct {
	cfg       Config
	auth      *authRegistry
	pwsh      string
	hostname  string
	startedAt time.Time
	audit     *auditLog
	jobs      *jobStore
	runs      *runRegistry // sync runs while they execute, for GET /joblist and jobkill
	locks     *lockRegistry
	pool      *warmPool

	// arp answers "which MAC does this source IP have" from the local
	// ARP/neighbour table, cached. Never SendARP — see arp.go for why.
	arp *arpCache

	cfgPath   string
	cfgMu     sync.Mutex
	cfgMtime  time.Time
	cfgStatAt time.Time
}

// cfgStatInterval throttles the stat that drives config hot reload. It is one of
// the pricier calls on a Windows host with real-time protection (the benchmark
// BenchmarkOsStatConfig puts it near 200µs), and a single request consults the
// config several times — the allow check, the denylist check and the key lookup
// each ask for it. The window is deliberately short: a change lands on the first
// request past it, which is well under an operator's round trip, while a burst
// of lookups within one request pays for a single stat.
const cfgStatInterval = 100 * time.Millisecond

func New(cfg Config) (*Server, error) {
	if err := os.MkdirAll(cfg.JobDir, 0o700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.LogDir, 0o700); err != nil {
		return nil, err
	}
	host, _ := os.Hostname()
	al, err := newAuditLog(cfg.LogDir)
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg:       cfg,
		auth:      newAuthRegistry(time.Duration(cfg.IdleTtlMs)*time.Millisecond, time.Duration(cfg.AbsTtlMs)*time.Millisecond),
		pwsh:      pwshPath(cfg.PwshPath),
		hostname:  host,
		startedAt: time.Now(),
		audit:     al,
	}
	s.jobs = newJobStore(s)
	s.runs = newRunRegistry()
	s.locks = newLockRegistry()
	s.cfgPath = ConfigPath(DataDir())
	if fi, err := os.Stat(s.cfgPath); err == nil {
		s.cfgMtime = fi.ModTime()
	}
	s.arp = newServerARPCache()
	s.loadState() // restore sessions + locks from a prior run (survive restart)
	return s, nil
}

// liveClients returns the current client roster, hot-reloading config.json if it
// changed on disk. This lets `remoted client add/rotate/rm` take effect on the
// running daemon without a restart — so enrolling or revoking a machine never
// drops live sessions or in-flight jobs.
func (s *Server) liveClients() []Client {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	s.reloadLocked()
	return s.cfg.Clients
}

// reloadLocked refreshes cfg.Clients and cfg.DenyIPs from config.json if it
// changed on disk. Caller must hold cfgMu.
//
// The stat is throttled (see cfgStatInterval): within the window the on-disk
// config is simply not re-read, so a change takes effect on the next request
// past it rather than on the next lookup.
func (s *Server) reloadLocked() {
	now := time.Now()
	if now.Sub(s.cfgStatAt) < cfgStatInterval {
		return
	}
	s.cfgStatAt = now
	if fi, err := os.Stat(s.cfgPath); err == nil && fi.ModTime().After(s.cfgMtime) {
		if nc, err := LoadConfig(s.cfgPath); err == nil {
			s.cfg.Clients = nc.Clients
			s.cfg.DenyIPs = nc.DenyIPs
			s.cfg.Paused = nc.Paused
			s.cfg.RequirePubkey = nc.RequirePubkey
			s.cfg.RequireMAC = nc.RequireMAC
			s.cfgMtime = fi.ModTime()
			s.audit.logf("config reloaded: %d client(s), %d deny, paused=%v",
				len(nc.Clients), len(nc.DenyIPs), nc.Paused)
		}
	}
}

// liveDenyIPs returns the current IP denylist, hot-reloading config.json if it
// changed on disk (same mechanism as liveClients).
func (s *Server) liveDenyIPs() []string {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	s.reloadLocked()
	return s.cfg.DenyIPs
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/ping", s.handlePing)
	mux.HandleFunc("/login", s.handleLogin)
	mux.HandleFunc("/logout", s.handleLogout)
	mux.HandleFunc("/whoami", s.guard(func(w http.ResponseWriter, r *http.Request, _ []byte) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "token": r.Header.Get(proto.HdrToken)})
	}))
	mux.HandleFunc("/run", s.handleRun)
	s.registerFS(mux)    // /fs/*
	s.registerJobs(mux)  // /jobs/*
	s.registerShot(mux)  // /shot, /clip
	s.registerLocks(mux) // /lock, /unlock, /locks, /fs/commit
	return mux
}

func (s *Server) PwshPath() string { return s.pwsh }

// isAnyIPRule reports whether an ip rule means "any source" — the key is then
// the only gate. Accepts "", "any", and "0.0.0.0" / "0.0.0.0/0" (the natural
// wildcard spellings). Centralized so the matcher and the firewall agree.
func isAnyIPRule(rule string) bool {
	rule = strings.TrimSpace(rule)
	return rule == "" || strings.EqualFold(rule, "any") || rule == "0.0.0.0" || rule == "0.0.0.0/0"
}

// ipRuleMatches tests a source IP against a client's ip rule, which may be an
// exact IP, a CIDR (e.g. 192.0.2.0/24), or a wildcard (""/"any"/"0.0.0.0",
// meaning key-only). See isAnyIPRule.
func ipRuleMatches(rule, ip string) bool {
	rule = strings.TrimSpace(rule)
	if isAnyIPRule(rule) {
		return true
	}
	if strings.Contains(rule, "/") {
		_, ipnet, err := net.ParseCIDR(rule)
		if err != nil {
			return false
		}
		p := net.ParseIP(ip)
		return p != nil && ipnet.Contains(p)
	}
	return rule == ip
}

// ipInDenyList matches a denylist rule against ip (exact IP or CIDR only). Blank
// entries are skipped and there is no "any"/"0.0.0.0" wildcard shortcut — a stray
// blank must not lock everyone out; deny a whole range with an explicit CIDR.
func ipInDenyList(rule, ip string) bool {
	rule = strings.TrimSpace(rule)
	if rule == "" {
		return false
	}
	if strings.Contains(rule, "/") {
		_, ipnet, err := net.ParseCIDR(rule)
		if err != nil {
			return false
		}
		p := net.ParseIP(ip)
		return p != nil && ipnet.Contains(p)
	}
	return rule == ip
}

// isDenied reports whether srcIP is on the denylist. Deny takes precedence over
// every allow rule, including a "0.0.0.0"/"any" wildcard client.
func (s *Server) isDenied(srcIP string) bool {
	for _, rule := range s.liveDenyIPs() {
		if ipInDenyList(rule, srcIP) {
			return true
		}
	}
	return false
}

// isAllowedIP reports whether srcIP is admitted: not on the denylist, and
// matching some enabled client's ip rule.
func (s *Server) isAllowedIP(srcIP string) bool {
	if s.isDenied(srcIP) {
		return false
	}
	for _, c := range s.liveClients() {
		if !c.Disabled && ipRuleMatches(c.IP, srcIP) {
			return true
		}
	}
	return false
}

// clientsMatching returns the enabled clients whose keys login may try for
// srcIP. A configured-IP entry (exact IP or CIDR) takes precedence: if any
// matches srcIP, only those are returned — a wildcard ("any"/"0.0.0.0") client
// is a fallback used only for source IPs that have no specific entry. So a
// machine with its own per-machine key can never be admitted by a shared
// wildcard key; it must use its own.
func (s *Server) clientsMatching(srcIP string) []Client {
	if s.isDenied(srcIP) {
		return nil // denylist wins over every allow rule, including a wildcard
	}
	var specific, wildcard []Client
	for _, c := range s.liveClients() {
		if c.Disabled || !ipRuleMatches(c.IP, srcIP) {
			continue
		}
		if isAnyIPRule(c.IP) {
			wildcard = append(wildcard, c)
		} else {
			specific = append(specific, c)
		}
	}
	if len(specific) > 0 {
		return specific
	}
	return wildcard
}

func (s *Server) legacyKeyFor(name string) ([]byte, bool) {
	for _, c := range s.liveClients() {
		if c.Name == name {
			if c.Disabled { // disabling cuts off in-flight sessions too
				return nil, false
			}
			return c.keyBytes()
		}
	}
	return nil, false
}

func isLoopback(ip string) bool {
	p := net.ParseIP(ip)
	return p != nil && p.IsLoopback()
}

// readBody enforces the size cap and returns the bytes for signature checking.
func (s *Server) readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxBodyBytes)
	b, err := io.ReadAll(r.Body)
	if err != nil {
		writeErr(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, "body too large")
		return nil, false
	}
	return b, true
}

// ---- handlers ----

func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	src := clientIP(r)
	if !isLoopback(src) && !s.isAllowedIP(src) {
		denied(w)
		return
	}
	writeJSON(w, http.StatusOK, proto.PingResponse{
		Hostname:  s.hostname,
		Version:   Version,
		Pid:       os.Getpid(),
		StartedAt: s.startedAt.Format(time.RFC3339),
		Proto:     proto.ProtoVersion,
		Build:     BuildLine(),
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, proto.CodeBadRequest, "POST only")
		return
	}
	if s.livePaused() {
		writeErr(w, http.StatusServiceUnavailable, proto.CodePaused,
			"server is paused by its operator; not accepting new logins")
		return
	}
	src := clientIP(r)
	body, ok := s.readBody(w, r)
	if !ok {
		return
	}
	now := time.Now()
	ts := r.Header.Get(proto.HdrTs)
	nonce := r.Header.Get(proto.HdrNonce)
	sig := r.Header.Get(proto.HdrSig)

	// Public-key auth: the body offers the public key and the signature is
	// Ed25519 by the client's own private key. A legacy client sends "{}", so
	// this branch is simply not taken for it.
	var lr proto.LoginRequest
	if err := json.Unmarshal(body, &lr); err == nil && lr.Pubkey != "" {
		s.handlePubkeyLogin(w, r, body, src, ts, nonce, sig, lr.Pubkey, now)
		return
	}

	// Public-key-only policy: refuse the shared-key path outright and say why.
	// This one is reported verbatim because the client can act on it — generate
	// a keypair and have it enrolled — whereas every other rejection below stays
	// opaque so a probe learns nothing.
	if s.liveRequirePubkey() {
		s.audit.logf("login DENY src=%s (shared key refused: public-key auth required)", src)
		writeErr(w, http.StatusUnauthorized, proto.CodePubkeyRequired,
			"this server requires public-key auth; run `remote keygen` here and have the operator enroll the printed key (`remoted client add --pubkey ...`)")
		return
	}

	// Timestamp/nonce are checked once (checkCommon records the nonce, so it must
	// not run per candidate). Then try each client whose ip rule admits this
	// source, matching the signature against that client's own key. All failures
	// collapse into one opaque denial after a fixed delay.
	var matched *Client
	if s.auth.checkCommon(ts, nonce, now) {
		for _, c := range s.clientsMatching(src) {
			if key, ok := c.keyBytes(); ok &&
				proto.Verify(key, r.Method, r.URL.RequestURI(), ts, nonce, body, sig) {
				cc := c
				matched = &cc
				break
			}
		}
	}
	if matched == nil {
		s.audit.logf("login DENY src=%s", src)
		denied(w)
		return
	}
	c := *matched

	resp := s.auth.login(c, src, now)
	resp.Hostname = s.hostname
	s.audit.logf("login OK src=%s client=%s token=%s", src, c.Name, resp.TokenId)
	writeJSON(w, http.StatusOK, resp)
}

// handlePubkeyLogin authenticates a client by the public key it offers, the way
// SSH does: the enrolled entry already holds that key, so nothing has to be
// issued back to the client and stored there. The chain, in order:
//
//  1. the source IP is not on the denylist;
//  2. an enabled entry enrolls this exact public key — the entry is the sole
//     authority, so revoking a machine is deleting or disabling its line and
//     nothing the client still holds can override that;
//  3. the source IP matches that entry's ip rule;
//  4. the source's MAC (read from the ARP table) matches the one the entry
//     names — a missing ARP entry FAILS the check, it never means "unbound";
//  5. timestamp and nonce are fresh;
//  6. the request signature verifies under the offered public key, which is
//     what proves possession of the private half.
//
// Failures are opaque: which step failed is not something an unauthorized
// caller gets to probe.
func (s *Server) handlePubkeyLogin(w http.ResponseWriter, r *http.Request, body []byte, src, ts, nonce, sig, pubkey string, now time.Time) {
	pub, err := proto.DecodePubKey(pubkey)
	if err != nil {
		s.audit.logf("login DENY src=%s (malformed public key)", src)
		denied(w)
		return
	}
	if s.isDenied(src) {
		s.audit.logf("login DENY src=%s (denylist)", src)
		denied(w)
		return
	}
	c, ok := s.clientByPubkey(pubkey)
	if !ok {
		s.audit.logf("login DENY src=%s (public key not enrolled)", src)
		denied(w)
		return
	}
	if !ipRuleMatches(c.IP, src) {
		s.audit.logf("login DENY src=%s client=%s (source does not match ip rule %q)", src, c.Name, c.IP)
		denied(w)
		return
	}
	// MAC binding. An entry that names a MAC always has it checked, policy or
	// not. With the policy on, an entry carrying NO MAC is not admissible
	// either — reported verbatim, since the fix is an operator action. A missing
	// ARP entry fails the check: "not in the table" is never "unbound".
	if c.MAC == "" {
		if s.liveRequireMAC() {
			s.audit.logf("login DENY src=%s client=%s (entry has no MAC; policy requires one)", src, c.Name)
			writeErr(w, http.StatusUnauthorized, proto.CodeMACRequired,
				"this server requires clients bound to a MAC; ask the operator to re-enroll with --mac")
			return
		}
	} else {
		mac, found := s.arp.lookup(src, now)
		if !found || !proto.MacEquals(mac, c.MAC) {
			s.audit.logf("login DENY src=%s client=%s (mac %q, entry wants %q)", src, c.Name, mac, c.MAC)
			denied(w)
			return
		}
	}
	if !s.auth.checkCommon(ts, nonce, now) {
		s.audit.logf("login DENY src=%s client=%s (ts/nonce)", src, c.Name)
		denied(w)
		return
	}
	if !proto.VerifyID(pub, r.Method, r.URL.RequestURI(), ts, nonce, body, sig) {
		s.audit.logf("login DENY src=%s client=%s (bad request signature)", src, c.Name)
		denied(w)
		return
	}
	resp := s.auth.loginPubkey(c, src, now, pub)
	resp.Hostname = s.hostname
	s.audit.logf("login OK src=%s client=%s token=%s", src, c.Name, resp.TokenId)
	writeJSON(w, http.StatusOK, resp)
}

// clientByPubkey finds the enabled entry that enrolled this public key. The
// entry is the authority: a key the operator removed stops working immediately,
// no matter what the client still holds.
func (s *Server) clientByPubkey(pubkey string) (Client, bool) {
	for _, c := range s.liveClients() {
		if c.Disabled || c.Pubkey == "" {
			continue
		}
		if c.Pubkey == pubkey {
			return c, true
		}
	}
	return Client{}, false
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	body, ok := s.readBody(w, r)
	if !ok {
		return
	}
	if ae := s.authcheck(r, body); ae != nil {
		denied(w)
		return
	}
	s.auth.logout(r.Header.Get(proto.HdrToken))
	writeJSON(w, http.StatusOK, map[string]string{"status": "logged_out"})
}

func (s *Server) handleRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, proto.CodeBadRequest, "POST only")
		return
	}
	body, ok := s.readBody(w, r)
	if !ok {
		return
	}
	if ae := s.authcheck(r, body); ae != nil {
		s.replyAuthErr(w, ae)
		return
	}
	var req proto.RunRequest
	if err := json.Unmarshal(body, &req); err != nil || req.Cmd == "" {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "invalid run request")
		return
	}

	token := r.Header.Get(proto.HdrToken)
	client, _ := s.auth.holderOf(token)
	who := jobOwner{token: token, client: client}

	if req.Async {
		id := s.jobs.start(req, who)
		s.audit.logf("run ASYNC src=%s job=%s cmd=%q", clientIP(r), id, req.Cmd)
		writeJSON(w, http.StatusOK, proto.RunResponse{JobId: id})
		return
	}

	resp, err := s.runSync(r.Context(), req, who)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, proto.CodeInternal, err.Error())
		return
	}
	s.audit.logf("run src=%s exit=%d dur=%dms timeout=%v killed=%v cmd=%q",
		clientIP(r), resp.ExitCode, resp.DurationMs, resp.TimedOut, resp.Killed, req.Cmd)
	writeJSON(w, http.StatusOK, resp)
}

// pausedExempt lists the authenticated endpoints that stay reachable while the
// daemon is paused: session hygiene only. Ping is not guarded at all, so
// liveness checks keep working by construction.
var pausedExempt = map[string]bool{
	"/whoami": true,
	"/logout": true,
}

// authcheck runs the token verification shared by every non-login endpoint.
//
// The pause gate sits AFTER authentication on purpose: an unauthenticated
// caller must not be able to tell a paused server from a running one — it gets
// the same opaque 401 either way.
func (s *Server) authcheck(r *http.Request, body []byte) *authError {
	return s.authcheckSum(r, proto.BodySum(body))
}

// authcheckSum is authcheck given the body's digest instead of the body; see
// verifyTokenSum for what the caller then owes.
func (s *Server) authcheckSum(r *http.Request, sum string) *authError {
	src := clientIP(r)
	if !s.isAllowedIP(src) {
		return &authError{proto.CodeUnauthorized}
	}
	if ae := s.auth.verifyTokenSum(r, sum, src, time.Now(), s.legacyKeyFor); ae != nil {
		return ae
	}
	if s.livePaused() && !pausedExempt[r.URL.Path] {
		return &authError{proto.CodePaused}
	}
	return nil
}

func (s *Server) replyAuthErr(w http.ResponseWriter, ae *authError) {
	switch ae.code {
	case proto.CodeTokenExpired:
		// The one auth failure the client is told about verbatim, so it can re-login.
		writeErr(w, http.StatusUnauthorized, proto.CodeTokenExpired, "token expired")
	case proto.CodePaused:
		// Not an auth problem: say so, so callers wait instead of re-logging.
		writeErr(w, http.StatusServiceUnavailable, proto.CodePaused,
			"server is paused by its operator; not accepting new work")
	default:
		denied(w)
	}
}

// ---- response helpers ----

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, proto.ErrorResponse{Error: msg, Code: code})
}

// denied is the uniform opaque rejection: same body, same status, fixed delay.
func denied(w http.ResponseWriter) {
	time.Sleep(200 * time.Millisecond)
	writeErr(w, http.StatusUnauthorized, proto.CodeUnauthorized, "unauthorized")
}
