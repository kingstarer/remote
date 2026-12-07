package client

import (
	"encoding/json"
	"errors"
	"hash/crc32"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"remote/internal/proto"
)

// ---- HTTP ops ----

func (c *Client) Lock(s Session, paths []string, ttlMs int64, hard bool, reason string) (proto.LockResponse, error) {
	var out proto.LockResponse
	body, _ := json.Marshal(proto.LockRequest{Paths: paths, TtlMs: ttlMs, Hard: hard, Reason: reason})
	rb, _, err := c.doToken(s, "POST", "/lock", body, 30*time.Second)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(rb, &out)
}

func (c *Client) Unlock(s Session, paths, tokens []string) error {
	body, _ := json.Marshal(proto.UnlockRequest{Paths: paths, Tokens: tokens})
	_, _, err := c.doToken(s, "POST", "/unlock", body, 30*time.Second)
	return err
}

func (c *Client) Renew(s Session, paths, tokens []string, ttlMs int64) error {
	body, _ := json.Marshal(proto.RenewRequest{Paths: paths, Tokens: tokens, TtlMs: ttlMs})
	_, _, err := c.doToken(s, "POST", "/lock/renew", body, 30*time.Second)
	return err
}

func (c *Client) Locks(s Session) (proto.LocksResponse, error) {
	var out proto.LocksResponse
	rb, _, err := c.doToken(s, "GET", "/locks", nil, 15*time.Second)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(rb, &out)
}

// Commit sends a local file back with lock fencing + baseline + integrity data.
// Like Upload it streams the file (see postFile) and falls back to the buffered
// /fs/commit when the server has no streaming route.
func (c *Client) Commit(s Session, local, remote, token string, baseCrc uint32, baseSize int64, unlock bool) (proto.CommitResponse, error) {
	var out proto.CommitResponse
	d, err := hashFile(local)
	if err != nil {
		return out, err
	}
	q := url.Values{}
	q.Set("path", remote)
	q.Set("token", token)
	q.Set("baseCrc", strconv.FormatUint(uint64(baseCrc), 10))
	q.Set("baseSize", strconv.FormatInt(baseSize, 10))
	q.Set("newCrc", strconv.FormatUint(uint64(d.crc32), 10))
	q.Set("newSize", strconv.FormatInt(d.size, 10))
	if unlock {
		q.Set("unlock", "1")
	}
	rb, err := c.postFile(s, "/fs/commit-stream?"+q.Encode(), local, d)
	if errors.Is(err, errNoStreamEndpoint) {
		return c.commitBuffered(s, local, q)
	}
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(rb, &out)
}

// commitBuffered is the checkin for servers without /fs/commit-stream. The file
// is read again and its crc/size restated, so a change since the first read
// fails the server's integrity check instead of committing a mixture.
func (c *Client) commitBuffered(s Session, local string, q url.Values) (proto.CommitResponse, error) {
	var out proto.CommitResponse
	data, err := os.ReadFile(local)
	if err != nil {
		return out, err
	}
	q.Set("newCrc", strconv.FormatUint(uint64(crc32.ChecksumIEEE(data)), 10))
	q.Set("newSize", strconv.FormatInt(int64(len(data)), 10))
	rb, _, err := c.doToken(s, "POST", "/fs/commit?"+q.Encode(), data, 10*time.Minute)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(rb, &out)
}

// ---- local grant store (~/.remote/locks.json) ----
//
// Records which remote paths this hub holds, with the fencing token and the
// baseline captured at checkout, so checkin can commit without re-stating them.
// Contains lock tokens only (not the client key); safe enough on disk.

type GrantRec struct {
	Remote    string `json:"remote"`
	Local     string `json:"local"`
	Token     string `json:"token"`
	BaseCrc   uint32 `json:"baseCrc"`
	BaseSize  int64  `json:"baseSize"`
	ExpiresAt string `json:"expiresAt"`
}

func grantsPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".remote", "locks.json")
}

func normKey(remote string) string { return strings.ToLower(filepath.Clean(remote)) }

func LoadGrants() map[string]GrantRec {
	m := map[string]GrantRec{}
	b, err := os.ReadFile(grantsPath())
	if err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func saveGrants(m map[string]GrantRec) error {
	p := grantsPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	return os.WriteFile(p, b, 0o600)
}

func SaveGrant(g GrantRec) error {
	m := LoadGrants()
	m[normKey(g.Remote)] = g
	return saveGrants(m)
}

func GetGrant(remote string) (GrantRec, bool) {
	g, ok := LoadGrants()[normKey(remote)]
	return g, ok
}

func RemoveGrant(remote string) {
	m := LoadGrants()
	delete(m, normKey(remote))
	_ = saveGrants(m)
}
