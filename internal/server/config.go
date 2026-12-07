package server

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"remote/internal/proto"
)

// Client is one allowed caller. Two credential shapes coexist while the
// certificate scheme is phased in:
//
//   - legacy: Key is a shared secret the client signs /login with. Kept only
//     for machines that have not been migrated yet.
//   - cert:   Pubkey is the client's own Ed25519 public key. The client signs
//     with a private key that never leaves its machine, and carries a
//     certificate issued by the server's signing key. Such an entry holds no
//     secret at all — the server cannot impersonate that client, so this
//     config file is safe to read, copy or back up.
//
// A cert entry is also bound to a source IP rule (IP) and, in strict mode, to
// a MAC.
type Client struct {
	Name     string `json:"name"`
	IP       string `json:"ip"`
	Key      string `json:"key,omitempty"`      // shared secret; the other supported credential, not a legacy path
	Pubkey   string `json:"pubkey,omitempty"`   // the machine's own Ed25519 public key
	MAC      string `json:"mac,omitempty"`      // bound MAC, normalized (checked against ARP)
	Remark   string `json:"remark,omitempty"`   // free-form label shown in `client ls`
	Disabled bool   `json:"disabled,omitempty"` // true => temporarily blocked; enable to restore
}

// IsPubkey reports whether this entry authenticates by public key.
func (c Client) IsPubkey() bool { return c.Pubkey != "" }

// PubKeyBytes decodes the entry's client public key.
func (c Client) PubKeyBytes() (ed25519.PublicKey, error) {
	if c.Pubkey == "" {
		return nil, errors.New("client has no public key (legacy key entry)")
	}
	return proto.DecodePubKey(c.Pubkey)
}

// keyBytes returns the key's raw bytes. The key is an arbitrary string — a
// generated random one, or a human-chosen password — used directly as the HMAC
// secret, so it need not be base64.
func (c Client) keyBytes() ([]byte, bool) {
	if c.Key == "" {
		return nil, false
	}
	return []byte(c.Key), true
}

// Config is the on-disk server configuration. It lives on the operator's own
// machine, so the client keys sit here in the clear by design — DPAPI would buy
// nothing here and would break the SYSTEM watchdog's ability to restart the
// daemon before the operator logs in.
type Config struct {
	Listen  string   `json:"listen"` // e.g. "0.0.0.0:9135"
	Clients []Client `json:"clients"`
	// Paused refuses NEW work with 503/paused while leaving the process and its
	// running jobs alone — the switch for "a human needs to touch this machine".
	// Lives here so the running daemon picks it up through its config hot-reload.
	Paused bool `json:"paused,omitempty"`
	// RequirePubkey refuses the legacy shared-key login outright: with it on, a
	// certificate is the only way in, so no machine holds a credential the
	// server also knows. RequireMAC refuses a certificate that is not bound to
	// a MAC — the check that stops a copied certificate from being replayed
	// from a machine that took over the same static IP. Both default to off so
	// existing installs keep working; see `remoted cert require|mac`.
	RequirePubkey bool     `json:"requirePubkey,omitempty"`
	RequireMAC    bool     `json:"requireMac,omitempty"`
	DenyIPs       []string `json:"denyIPs,omitempty"` // blocked IPs/CIDRs; deny wins over every allow rule (incl. 0.0.0.0)
	MaxBodyBytes  int64    `json:"maxBodyBytes"`      // hard cap on any request body
	DefaultRunMs  int64    `json:"defaultRunMs"`      // default /run timeout
	IdleTtlMs     int64    `json:"idleTtlMs"`         // session sliding-idle window
	AbsTtlMs      int64    `json:"absTtlMs"`          // session absolute cap
	DefaultLockMs int64    `json:"defaultLockMs"`     // default file-lock lease
	JobDir        string   `json:"jobDir"`            // where async job output is spooled
	LogDir        string   `json:"logDir"`
	PwshPath      string   `json:"pwshPath"` // override shell path; "" => auto-detect
	PoolSize      int      `json:"poolSize"` // pre-warmed pwsh kept idle for `run` (0 = off)
}

// DefaultConfig fills sensible values. Listen binds all interfaces; the inbound
// firewall rule (scoped to the one allowed source IP) plus the app-layer IP
// allowlist are what actually gate access, and binding all interfaces means a
// DHCP address change on the host does not silently break the listener.
func DefaultConfig(dataDir string) Config {
	return Config{
		Listen:       "0.0.0.0:9135",
		Clients:      nil,
		MaxBodyBytes: 512 << 20, // 512 MiB, for file uploads
		// 30 min, not 60 s. Reaching it kills the run and its work, while a run
		// that merely outlives its caller keeps going and is listed by `remote
		// jobs`; a stuck run is found and stopped there, which is cheaper than
		// killing every command that takes more than a minute.
		DefaultRunMs:  30 * 60 * 1000,
		IdleTtlMs:     12 * 3600 * 1000, // 12h since last use
		AbsTtlMs:      7 * 24 * 3600 * 1000,
		DefaultLockMs: 10 * 60 * 1000, // 10 min lease
		// 4, not 8. Measured end to end on an 8-core/16-thread Windows 10 desktop (median of 15 empty `run`s,
		// and wall clock for 4 concurrent ones), pool size vs. cost:
		//
		//   size  serial   4-way burst   resident pwsh
		//      0   ~395ms            -             0 MB
		//      2    247ms       ~440ms           161 MB
		//      4    255ms       ~277ms           306 MB
		//      8    247ms       ~285ms           647 MB
		//
		// 4 matches 8 on both access patterns and gives back ~340 MB. Dropping
		// the pool entirely is not an option it might look like: without it an
		// empty `run` costs ~395ms against ~250ms warm, so the pool is paying
		// for itself — it was the size, not the idea, that was wrong.
		PoolSize: 4,
		JobDir:   filepath.Join(dataDir, "jobs"),
		LogDir:   filepath.Join(dataDir, "logs"),
	}
}

// DataDir is %ProgramData%\remote (falls back to the executable's directory).
func DataDir() string {
	if pd := os.Getenv("ProgramData"); pd != "" {
		return filepath.Join(pd, "remote")
	}
	exe, err := os.Executable()
	if err == nil {
		return filepath.Join(filepath.Dir(exe), "data")
	}
	return "data"
}

func ConfigPath(dataDir string) string { return filepath.Join(dataDir, "config.json") }

func LoadConfig(path string) (Config, error) {
	var c Config
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("parse %s: %w", path, err)
	}
	return c, nil
}

func SaveConfig(path string, c Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// NewKey returns a fresh base64 32-byte client key.
func NewKey() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b), nil
}
