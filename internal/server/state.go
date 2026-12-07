package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// persistState is the on-disk snapshot that lets sessions and locks survive a
// restart (nginx-style). Nonces are intentionally not persisted — the replay
// window is only ~120s, so a fresh set after restart is fine.
type persistState struct {
	Sessions []sessionState `json:"sessions"`
	Locks    []lockState    `json:"locks"`
}

func (s *Server) statePath() string { return filepath.Join(DataDir(), "state.json") }

// saveState snapshots the live sessions and locks to disk atomically.
func (s *Server) saveState() {
	st := persistState{Sessions: s.auth.export(), Locks: s.locks.export()}
	b, err := json.Marshal(st)
	if err != nil {
		return
	}
	_ = atomicWrite(s.statePath(), b)
}

// loadState restores sessions and locks written by a prior run.
func (s *Server) loadState() {
	b, err := os.ReadFile(s.statePath())
	if err != nil {
		return
	}
	var st persistState
	if json.Unmarshal(b, &st) != nil {
		return
	}
	s.auth.importSessions(st.Sessions)
	s.locks.importLocks(st.Locks, time.Now())
	s.audit.logf("state restored: %d session(s), %d lock(s)", len(st.Sessions), len(st.Locks))
}
