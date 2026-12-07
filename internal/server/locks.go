package server

import (
	"encoding/json"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"remote/internal/proto"
)

// lockEntry is one held advisory lease. Owner is the session token id — so two
// agents on the same hub (same client key) are still distinct owners and thus
// mutually exclusive. Token is a fencing id regenerated on each fresh grant.
type lockEntry struct {
	path       string
	owner      string
	token      string
	expiresAt  time.Time
	baseCRC    uint32
	baseSize   int64     // -1 if the file did not exist at lock time
	hard       bool      // true => an OS deny-write handle is held
	handle     uintptr   // open file handle for hard locks (0 if none / soft / new file)
	reason     string    // what the holder said it is doing; shown on collision
	acquiredAt time.Time // when this lease was first taken
	client     string    // registered client entry the owning session logged in as
	srcIP      string    // where that session connects from
}

// holder identifies who is taking a lock. The session id is the identity locks
// are keyed by — two agents on the same machine are deliberately distinct
// owners — while client/srcIP are what a human or another agent recognises.
type holder struct {
	owner  string
	client string
	srcIP  string
}

// Windows deny-write file hold: while the handle is open, other processes get a
// sharing violation on write (the user's editor can't save), but may still read.
var (
	procCreateFileW = kernel32.NewProc("CreateFileW")
	procCloseHandle = kernel32.NewProc("CloseHandle")
)

const (
	_genericRead   = 0x80000000
	_fileShareRead = 0x00000001 // deny write+delete to others; allow read
	_openExisting  = 3
	_fileAttrNorm  = 0x80
)

// holdFileHandle opens path with a deny-write share mode and returns the handle.
// A missing file (new-file checkout) or a dir yields (0, true): nothing to hold,
// but the lease is still fine. A real open failure (someone else has it
// write-locked) yields ok=false so the hard-lock acquire is refused.
func holdFileHandle(path string) (handle uintptr, ok bool) {
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return 0, true
	}
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, false
	}
	h, _, _ := procCreateFileW.Call(uintptr(unsafe.Pointer(p)),
		_genericRead, _fileShareRead, 0, _openExisting, _fileAttrNorm, 0)
	if h == 0 || h == ^uintptr(0) { // NULL or INVALID_HANDLE_VALUE
		return 0, false
	}
	return h, true
}

func closeHandle(h uintptr) {
	if h != 0 && h != ^uintptr(0) {
		procCloseHandle.Call(h)
	}
}

type lockRegistry struct {
	mu    sync.Mutex
	locks map[string]*lockEntry
}

func newLockRegistry() *lockRegistry { return &lockRegistry{locks: map[string]*lockEntry{}} }

// lockState is the serializable form of a lock (for restart persistence).
type lockState struct {
	Path       string    `json:"path"`
	Owner      string    `json:"owner"`
	Token      string    `json:"token"`
	ExpiresAt  time.Time `json:"expiresAt"`
	BaseCRC    uint32    `json:"baseCRC"`
	BaseSize   int64     `json:"baseSize"`
	Hard       bool      `json:"hard"`
	Reason     string    `json:"reason,omitempty"`
	AcquiredAt time.Time `json:"acquiredAt"`
	Client     string    `json:"client,omitempty"`
	SrcIP      string    `json:"srcIP,omitempty"`
}

func (lr *lockRegistry) export() []lockState {
	lr.mu.Lock()
	defer lr.mu.Unlock()
	out := make([]lockState, 0, len(lr.locks))
	for _, e := range lr.locks {
		out = append(out, lockState{e.path, e.owner, e.token, e.expiresAt, e.baseCRC, e.baseSize, e.hard, e.reason, e.acquiredAt, e.client, e.srcIP})
	}
	return out
}

// importLocks restores locks after a restart. Expired ones are dropped. A hard
// lock re-opens its OS deny-write handle; if that file is now busy the lock is
// kept as soft (the commit-time baseline check still guards against clobbering).
func (lr *lockRegistry) importLocks(in []lockState, now time.Time) {
	lr.mu.Lock()
	defer lr.mu.Unlock()
	for _, ls := range in {
		if ls.ExpiresAt.Before(now) {
			continue
		}
		e := &lockEntry{
			path: ls.Path, owner: ls.Owner, token: ls.Token, expiresAt: ls.ExpiresAt,
			baseCRC: ls.BaseCRC, baseSize: ls.BaseSize, hard: ls.Hard,
			reason: ls.Reason, acquiredAt: ls.AcquiredAt,
			client: ls.Client, srcIP: ls.SrcIP,
		}
		if ls.Hard {
			if h, ok := holdFileHandle(ls.Path); ok {
				e.handle = h
			} else {
				e.hard = false // could not re-hold; fall back to soft
			}
		}
		lr.locks[ls.Path] = e
	}
}

// normPath makes a case-insensitive, cleaned key (Windows paths).

// acquiredAt keeps the original timestamp when the same owner re-locks a path —
// `lock` doubles as a renew, and "held since 10:02" is only useful if it does
// not reset every time the holder extends the lease.
func acquiredAt(prev *lockEntry, now time.Time) time.Time {
	if prev != nil && !prev.acquiredAt.IsZero() {
		return prev.acquiredAt
	}
	return now
}

// keepReason lets a re-lock without --reason inherit the reason already on
// record, so extending a lease does not silently blank out why it is held.
func keepReason(prev *lockEntry, reason string) string {
	if reason == "" && prev != nil {
		return prev.reason
	}
	return reason
}
func normPath(p string) string { return strings.ToLower(filepath.Clean(p)) }

// fileCRC returns the CRC32(IEEE) and size of a file; size is -1 if absent, or
// if the file cannot be read as a whole.
//
// The hash is fed while reading rather than from a whole-file buffer: locking a
// 100MB file used to allocate 100MB just to compute a 4-byte checksum, which
// showed up as a GC spike on every acquire.
func fileCRC(path string) (uint32, int64) {
	f, err := os.Open(path)
	if err != nil {
		return 0, -1
	}
	defer f.Close()
	h := crc32.NewIEEE()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, -1
	}
	return h.Sum32(), n
}

func (lr *lockRegistry) pruneLocked(now time.Time) {
	for k, e := range lr.locks {
		if e.expiresAt.Before(now) {
			closeHandle(e.handle) // release the OS hold when the lease lapses
			delete(lr.locks, k)
		}
	}
}

// tryAcquire is non-blocking and all-or-nothing: if any requested path is held
// by a different, unexpired owner it acquires nothing and reports the conflict.
// Because it never waits, no circular-wait can form — deadlock is impossible by
// construction. Paths are handled in sorted order for a stable acquire order.
func (lr *lockRegistry) tryAcquire(h holder, paths []string, ttl time.Duration, hard bool, reason string, now time.Time) ([]proto.Grant, *proto.LockInfo) {
	owner := h.owner
	type pair struct{ orig, norm string }
	ps := make([]pair, 0, len(paths))
	for _, p := range paths {
		ps = append(ps, pair{p, normPath(p)})
	}
	sort.Slice(ps, func(i, j int) bool { return ps[i].norm < ps[j].norm })

	lr.mu.Lock()
	defer lr.mu.Unlock()
	lr.pruneLocked(now)

	// Conflict check first — acquire nothing on any conflict.
	for _, p := range ps {
		if e := lr.locks[p.norm]; e != nil && e.owner != owner && e.expiresAt.After(now) {
			return nil, &proto.LockInfo{
				Path: p.orig, Owner: maskOwner(e.owner), ExpiresAt: e.expiresAt.Format(time.RFC3339),
				Hard: e.hard, Reason: e.reason, AcquiredAt: e.acquiredAt.Format(time.RFC3339),
				Client: e.client, SrcIP: e.srcIP,
			}
		}
	}

	// Prepare pass: for hard locks, open the OS deny-write handles here so we can
	// roll back cleanly (all-or-nothing) if any file is already write-locked.
	type prep struct {
		norm, orig, token string
		hard              bool
		handle            uintptr
	}
	preps := make([]prep, 0, len(ps))
	var openedNow []uintptr
	for _, p := range ps {
		e := lr.locks[p.norm]
		token := randHex(12)
		handle := uintptr(0)
		hardThis := hard
		if e != nil && e.owner == owner {
			token = e.token // reentrant: keep the fencing token and any existing handle
			handle = e.handle
			hardThis = hard || e.hard
		}
		if hardThis && handle == 0 {
			h, ok := holdFileHandle(p.orig)
			if !ok {
				for _, oh := range openedNow {
					closeHandle(oh)
				}
				return nil, &proto.LockInfo{
					Path:      p.orig,
					Owner:     "", // "" => the message is the reason string below
					ExpiresAt: "hard-lock failed: file is open/write-locked by another process on the host",
				}
			}
			handle = h
			if h != 0 {
				openedNow = append(openedNow, h)
			}
		}
		preps = append(preps, prep{p.norm, p.orig, token, hardThis, handle})
	}

	// Commit pass.
	grants := make([]proto.Grant, 0, len(preps))
	exp := now.Add(ttl)
	for _, pr := range preps {
		crc, size := fileCRC(pr.orig)
		lr.locks[pr.norm] = &lockEntry{
			path: pr.norm, owner: owner, token: pr.token,
			expiresAt: exp, baseCRC: crc, baseSize: size,
			hard: pr.hard, handle: pr.handle,
			reason: keepReason(lr.locks[pr.norm], reason), acquiredAt: acquiredAt(lr.locks[pr.norm], now),
			client: h.client, srcIP: h.srcIP,
		}
		grants = append(grants, proto.Grant{
			Path: pr.orig, Token: pr.token,
			ExpiresAt: exp.Format(time.RFC3339),
			Crc32:     crc, Size: size,
		})
	}
	return grants, nil
}

func (lr *lockRegistry) renew(owner string, paths, tokens []string, ttl time.Duration, now time.Time) bool {
	lr.mu.Lock()
	defer lr.mu.Unlock()
	lr.pruneLocked(now)
	// Validate all before mutating any. An empty token means "owner-only" (the
	// caller didn't cache a fencing token); a non-empty one must match.
	for i, p := range paths {
		e := lr.locks[normPath(p)]
		if e == nil || e.owner != owner || (i < len(tokens) && tokens[i] != "" && e.token != tokens[i]) {
			return false
		}
	}
	for _, p := range paths {
		lr.locks[normPath(p)].expiresAt = now.Add(ttl)
	}
	return true
}

func (lr *lockRegistry) release(owner string, paths, tokens []string) {
	lr.mu.Lock()
	defer lr.mu.Unlock()
	for i, p := range paths {
		np := normPath(p)
		if e := lr.locks[np]; e != nil && e.owner == owner &&
			(i >= len(tokens) || tokens[i] == "" || e.token == tokens[i]) {
			closeHandle(e.handle) // release the OS hold
			delete(lr.locks, np)
		}
	}
}

// releaseHold drops the OS deny-write handle (keeping the lease/hard flag) so the
// daemon can overwrite the file during commit.
func (lr *lockRegistry) releaseHold(path string) {
	lr.mu.Lock()
	defer lr.mu.Unlock()
	if e := lr.locks[normPath(path)]; e != nil {
		closeHandle(e.handle)
		e.handle = 0
	}
}

// reacquireHold re-opens the deny-write handle after a commit that keeps the
// (hard) lock. No-op for soft locks.
func (lr *lockRegistry) reacquireHold(path string) {
	lr.mu.Lock()
	defer lr.mu.Unlock()
	if e := lr.locks[normPath(path)]; e != nil && e.hard {
		if h, ok := holdFileHandle(path); ok {
			e.handle = h
		}
	}
}

// verifyOwner returns the entry if owner holds path with a matching token and it
// has not expired.
func (lr *lockRegistry) verifyOwner(owner, path, token string, now time.Time) *lockEntry {
	lr.mu.Lock()
	defer lr.mu.Unlock()
	e := lr.locks[normPath(path)]
	if e == nil || e.owner != owner || e.token != token || e.expiresAt.Before(now) {
		return nil
	}
	return e
}

func (lr *lockRegistry) list(owner string, now time.Time) []proto.LockInfo {
	lr.mu.Lock()
	defer lr.mu.Unlock()
	lr.pruneLocked(now)
	out := make([]proto.LockInfo, 0, len(lr.locks))
	for _, e := range lr.locks {
		out = append(out, proto.LockInfo{
			Path: e.path, Owner: maskOwner(e.owner),
			ExpiresAt: e.expiresAt.Format(time.RFC3339), Mine: e.owner == owner,
			Hard: e.hard, Reason: e.reason,
			AcquiredAt: e.acquiredAt.Format(time.RFC3339),
			Client:     e.client, SrcIP: e.srcIP,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func maskOwner(tok string) string {
	if len(tok) > 8 {
		return tok[:8]
	}
	return tok
}

// ---- handlers ----

func (s *Server) registerLocks(mux *http.ServeMux) {
	mux.HandleFunc("/lock", s.guard(s.handleLock))
	mux.HandleFunc("/lock/renew", s.guard(s.handleRenew))
	mux.HandleFunc("/unlock", s.guard(s.handleUnlock))
	mux.HandleFunc("/locks", s.guard(s.handleLocks))
	mux.HandleFunc("/fs/commit", s.guard(s.handleCommit))
	mux.HandleFunc("/fs/commit-stream", s.fsCommitStream) // authenticates from headers before reading the body, so not guard
}

func (s *Server) ttlOr(ms int64) time.Duration {
	if ms > 0 {
		return time.Duration(ms) * time.Millisecond
	}
	if s.cfg.DefaultLockMs > 0 {
		return time.Duration(s.cfg.DefaultLockMs) * time.Millisecond
	}
	return 10 * time.Minute // fallback so a stale config never yields a 0-length lease
}

// holderLabel names a lock holder for a human. The machine is what anyone
// actually recognises; the session id is kept alongside it because two agents
// on one machine are separate owners and only the session tells them apart.
func holderLabel(l *proto.LockInfo) string {
	if l.Client == "" {
		return l.Owner
	}
	label := l.Client
	if l.SrcIP != "" {
		label += " (" + l.SrcIP + ")"
	}
	if l.Owner != "" {
		label += " session " + l.Owner
	}
	return label
}

func (s *Server) handleLock(w http.ResponseWriter, r *http.Request, body []byte) {
	var req proto.LockRequest
	if err := json.Unmarshal(body, &req); err != nil || len(req.Paths) == 0 {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "invalid lock request")
		return
	}
	owner := r.Header.Get(proto.HdrToken)
	client, srcIP := s.auth.holderOf(owner)
	h := holder{owner: owner, client: client, srcIP: srcIP}
	grants, conflict := s.locks.tryAcquire(h, req.Paths, s.ttlOr(req.TtlMs), req.Hard, req.Reason, time.Now())
	if conflict != nil {
		msg := "path held by " + holderLabel(conflict) + " until " + conflict.ExpiresAt
		if conflict.Reason != "" {
			msg += " — " + conflict.Reason
		}
		if conflict.Owner == "" && conflict.Client == "" { // external OS-lock failure: reason carried in ExpiresAt
			msg = conflict.ExpiresAt + " (" + conflict.Path + ")"
		}
		s.audit.logf("lock CONFLICT owner=%s path=%q reason=%q", maskOwner(owner), conflict.Path, msg)
		writeJSON(w, http.StatusConflict, proto.ErrorResponse{Error: msg, Code: proto.CodeLockHeld})
		return
	}
	s.audit.logf("lock OK owner=%s client=%s hard=%v reason=%q paths=%v",
		maskOwner(owner), client, req.Hard, req.Reason, req.Paths)
	writeJSON(w, http.StatusOK, proto.LockResponse{Grants: grants})
}

func (s *Server) handleRenew(w http.ResponseWriter, r *http.Request, body []byte) {
	var req proto.RenewRequest
	if err := json.Unmarshal(body, &req); err != nil || len(req.Paths) == 0 {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "invalid renew request")
		return
	}
	owner := r.Header.Get(proto.HdrToken)
	if !s.locks.renew(owner, req.Paths, req.Tokens, s.ttlOr(req.TtlMs), time.Now()) {
		writeErr(w, http.StatusConflict, proto.CodeNotOwner, "not the lock owner (or lease already expired)")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "renewed"})
}

func (s *Server) handleUnlock(w http.ResponseWriter, r *http.Request, body []byte) {
	var req proto.UnlockRequest
	if err := json.Unmarshal(body, &req); err != nil || len(req.Paths) == 0 {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "invalid unlock request")
		return
	}
	owner := r.Header.Get(proto.HdrToken)
	s.locks.release(owner, req.Paths, req.Tokens)
	s.audit.logf("unlock owner=%s paths=%v", maskOwner(owner), req.Paths)
	writeJSON(w, http.StatusOK, map[string]string{"status": "unlocked"})
}

func (s *Server) handleLocks(w http.ResponseWriter, r *http.Request, _ []byte) {
	owner := r.Header.Get(proto.HdrToken)
	writeJSON(w, http.StatusOK, proto.LocksResponse{Locks: s.locks.list(owner, time.Now())})
}

// handleCommit is a lock-verified, baseline-checked write-back. Query params:
//
//	path, token, baseCrc, baseSize, newCrc, newSize, unlock (0/1)
//
// The body is the new file content. All three checks must pass before the file
// is overwritten: fencing (you own the lock), baseline (nobody changed the file
// under you), and integrity (the bytes match the declared crc/size).
func (s *Server) handleCommit(w http.ResponseWriter, r *http.Request, body []byte) {
	q := r.URL.Query()
	path := q.Get("path")
	token := q.Get("token")
	owner := r.Header.Get(proto.HdrToken)
	if path == "" || token == "" {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "missing path/token")
		return
	}

	// Fencing and baseline: you hold the lock, and the file on disk still
	// matches what it was at lock time.
	if !s.commitStillValid(w, owner, path, token, q) {
		return
	}

	// Integrity: the uploaded bytes must match the declared crc/size.
	newSize, _ := strconv.ParseInt(q.Get("newSize"), 10, 64)
	newCrc64, _ := strconv.ParseUint(q.Get("newCrc"), 10, 32)
	gotCrc := crc32.ChecksumIEEE(body)
	if int64(len(body)) != newSize || gotCrc != uint32(newCrc64) {
		writeErr(w, http.StatusBadRequest, proto.CodeIntegrity, "uploaded content crc/size mismatch")
		return
	}

	// Drop our own deny-write hold so the overwrite can proceed (a hard lock
	// would otherwise block the daemon's own write).
	s.locks.releaseHold(path)
	if err := atomicWrite(path, body); err != nil {
		s.locks.reacquireHold(path) // write failed: restore the hold
		writeErr(w, http.StatusInternalServerError, proto.CodeInternal, err.Error())
		return
	}
	unlocked := q.Get("unlock") == "1"
	if unlocked {
		s.locks.release(owner, []string{path}, []string{token})
	} else {
		s.locks.reacquireHold(path) // keep the lock => re-establish the hard hold
	}
	s.audit.logf("commit owner=%s path=%q bytes=%d unlock=%v", maskOwner(owner), path, len(body), unlocked)
	writeJSON(w, http.StatusOK, proto.CommitResponse{Crc32: gotCrc, Size: int64(len(body))})
}
