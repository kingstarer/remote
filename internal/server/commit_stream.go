package server

import (
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"time"

	"remote/internal/proto"
)

// fsCommitStream is /fs/commit without holding the file in memory: the checkin
// counterpart of fsUploadStream, authenticated the same way from its headers
// before the body is read. It runs handleCommit's three checks — fencing,
// baseline, integrity — with two changes that streaming allows and needs.
// Fencing and baseline are checked before the body is read, so a checkin that
// would be refused is refused without transferring the file. Both are checked
// again once the body has arrived, right before the rename, because an upload
// can take long enough for the lock to lapse or, under a soft lock, for someone
// to change the file.
func (s *Server) fsCommitStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, proto.CodeBadRequest, "POST only")
		return
	}
	sum := r.Header.Get(proto.HdrBodySha256)
	if !isLowerHexSHA256(sum) {
		s.audit.logf("commit-stream DENY src=%s (missing or malformed %s)", clientIP(r), proto.HdrBodySha256)
		denied(w)
		return
	}
	if ae := s.authcheckSum(r, sum); ae != nil {
		s.replyAuthErr(w, ae)
		return
	}
	q := r.URL.Query()
	path, token := q.Get("path"), q.Get("token")
	owner := r.Header.Get(proto.HdrToken)
	if path == "" || token == "" {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "missing path/token")
		return
	}
	if !s.commitStillValid(w, owner, path, token, q) {
		return
	}
	newSize, _ := strconv.ParseInt(q.Get("newSize"), 10, 64)
	newCrc, _ := strconv.ParseUint(q.Get("newCrc"), 10, 32)
	if newSize > s.cfg.MaxBodyBytes || r.ContentLength > s.cfg.MaxBodyBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, "body too large")
		return
	}

	body, err := receiveBody(filepath.Dir(path), http.MaxBytesReader(w, r.Body, s.cfg.MaxBodyBytes))
	if err != nil {
		s.audit.logf("commit-stream FAIL owner=%s path=%q bytes=%d err=%v", maskOwner(owner), path, body.n, err)
		var tooLarge *http.MaxBytesError
		var cut *bodyReadError
		switch {
		case errors.As(err, &tooLarge):
			writeErr(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, "body too large")
		case errors.As(err, &cut):
			writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, err.Error())
		default:
			writeErr(w, http.StatusInternalServerError, proto.CodeInternal, err.Error())
		}
		return
	}
	switch {
	case body.sha256 != sum:
		body.discard()
		writeErr(w, http.StatusBadRequest, proto.CodeIntegrity, errDigestMismatch.Error())
		return
	case body.n != newSize || body.crc32 != uint32(newCrc):
		body.discard()
		writeErr(w, http.StatusBadRequest, proto.CodeIntegrity, "uploaded content crc/size mismatch")
		return
	}
	if !s.commitStillValid(w, owner, path, token, q) {
		body.discard()
		return
	}

	// Drop our own deny-write hold for the rename only: the body was received
	// into a separate file while the hold kept everyone else out of the target.
	s.locks.releaseHold(path)
	if err := body.replace(path); err != nil {
		s.locks.reacquireHold(path)
		writeErr(w, http.StatusInternalServerError, proto.CodeInternal, err.Error())
		return
	}
	unlocked := q.Get("unlock") == "1"
	if unlocked {
		s.locks.release(owner, []string{path}, []string{token})
	} else {
		s.locks.reacquireHold(path)
	}
	s.audit.logf("commit owner=%s path=%q bytes=%d unlock=%v stream=1", maskOwner(owner), path, body.n, unlocked)
	writeJSON(w, http.StatusOK, proto.CommitResponse{Crc32: body.crc32, Size: body.n})
}

// commitStillValid runs the checks a checkin needs no body for: the caller holds
// the lock, and the file still matches the baseline recorded at checkout
// (baseSize -1: the file did not exist). It answers the request itself when
// either fails.
func (s *Server) commitStillValid(w http.ResponseWriter, owner, path, token string, q url.Values) bool {
	if s.locks.verifyOwner(owner, path, token, time.Now()) == nil {
		writeErr(w, http.StatusConflict, proto.CodeNotOwner, "you do not hold this lock (expired or never acquired)")
		return false
	}
	baseSize, _ := strconv.ParseInt(q.Get("baseSize"), 10, 64)
	baseCrc, _ := strconv.ParseUint(q.Get("baseCrc"), 10, 32)
	curCrc, curSize := fileCRC(path)
	if baseSize == -1 {
		if curSize != -1 {
			writeErr(w, http.StatusConflict, proto.CodeBaselineDiff, "expected a new file but one now exists at the target")
			return false
		}
	} else if curSize != baseSize || curCrc != uint32(baseCrc) {
		writeErr(w, http.StatusConflict, proto.CodeBaselineDiff,
			"file changed under you since lock time — re-pull and reconcile before committing")
		return false
	}
	return true
}
