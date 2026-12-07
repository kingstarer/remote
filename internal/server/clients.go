package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"

	"remote/internal/proto"
)

// This file is the multi-machine story: each controlling host is its own client
// entry with its own key. You enroll machines individually and revoke/rotate
// them individually — there is never one shared key to rotate for everyone.

// AddClient enrolls a new machine (fresh key, printed once). ipRule may be an
// exact IP, a CIDR, or a wildcard ("any" / "0.0.0.0", meaning key-only — any
// source IP allowed). Refuses to clobber an existing name unless rotate.
func AddClient(name, ipRule, customKey, pubkey, mac string, rotate bool) error {
	if name == "" {
		return fmt.Errorf("--name is required")
	}
	dd := DataDir()
	cfg, err := LoadConfig(ConfigPath(dd))
	if err != nil {
		return fmt.Errorf("no config (run `remoted install` first): %w", err)
	}

	// Public-key enrollment is the main path and works like appending to
	// authorized_keys: the machine generated the pair itself and hands over the
	// public half, so nothing secret is created here and nothing goes back.
	var normMAC string
	if pubkey != "" {
		if _, derr := proto.DecodePubKey(pubkey); derr != nil {
			return fmt.Errorf("--pubkey: %w", derr)
		}
		if strings.TrimSpace(mac) != "" {
			m, ok := proto.NormalizeMAC(mac)
			if !ok {
				return fmt.Errorf("--mac %q is not a MAC address (expected 12 hex digits)", mac)
			}
			normMAC = m
		}
	}
	// Shared key (legacy): a chosen password wins, else mint a strong random.
	key := ""
	if pubkey == "" {
		key = customKey
		if key == "" {
			if key, err = NewKey(); err != nil {
				return err
			}
		}
	}

	effectiveIP := ipRule
	found := false
	for i := range cfg.Clients {
		if !strings.EqualFold(cfg.Clients[i].Name, name) {
			continue
		}
		if !rotate {
			return fmt.Errorf("client %q already exists; use `client rotate --name %s` to replace its credential, or pick a new name", name, name)
		}
		if ipRule != "" { // rotate keeps the existing source unless --ip given
			cfg.Clients[i].IP = ipRule
		}
		// Replacing a credential clears the other kind outright: an entry must
		// never end up honouring both a stale key and a new public key.
		if pubkey != "" {
			cfg.Clients[i].Pubkey, cfg.Clients[i].MAC, cfg.Clients[i].Key = pubkey, normMAC, ""
		} else {
			cfg.Clients[i].Key, cfg.Clients[i].Pubkey, cfg.Clients[i].MAC = key, "", ""
		}
		effectiveIP = cfg.Clients[i].IP
		found = true
	}
	if !found {
		if effectiveIP == "" {
			effectiveIP = "any"
		}
		cfg.Clients = append(cfg.Clients, Client{
			Name: name, IP: effectiveIP, Key: key, Pubkey: pubkey, MAC: normMAC,
		})
	}
	if err := SaveConfig(ConfigPath(dd), cfg); err != nil {
		return err
	}
	verb := "enrolled"
	if found {
		verb = "re-enrolled"
	}
	if pubkey != "" {
		shownMAC := normMAC
		if shownMAC == "" {
			shownMAC = "(none)"
		}
		fmt.Printf("%s client %q by public key (source %s, mac %s).\n", verb, name, effectiveIP, shownMAC)
		fmt.Printf("On that machine:  remote --server <name> login --save\n")
		firewallHint()
		return nil
	}
	fmt.Printf("%s client %q with a shared key (source %s).\n", verb, name, effectiveIP)
	fmt.Println("\n=== SHARED KEY for this client (shown once) ===")
	fmt.Println(key)
	fmt.Println("==============================================")
	fmt.Printf("On that machine:  remote server add <name> --addr <this-host:%s> --host %s\n", portOf(cfg.Listen), hostnameOr())
	fmt.Println("                  REMOTE_KEY=<key> remote --server <name> login --save")
	firewallHint()
	return nil
}

// RemoveClient revokes one machine. Its key stops working immediately; all other
// clients are untouched.
func RemoveClient(name string) error {
	dd := DataDir()
	cfg, err := LoadConfig(ConfigPath(dd))
	if err != nil {
		return err
	}
	out := cfg.Clients[:0]
	removed := false
	for _, c := range cfg.Clients {
		if strings.EqualFold(c.Name, name) {
			removed = true
			continue
		}
		out = append(out, c)
	}
	if !removed {
		return fmt.Errorf("no client named %q", name)
	}
	cfg.Clients = out
	if err := SaveConfig(ConfigPath(dd), cfg); err != nil {
		return err
	}
	fmt.Printf("revoked client %q\n", name)
	firewallHint()
	return nil
}

// ListClients shows enrolled machines: name, source rule, state, and a key
// fingerprint (never the key itself).
func ListClients() error {
	cfg, err := LoadConfig(ConfigPath(DataDir()))
	if err != nil {
		return err
	}
	if len(cfg.Clients) == 0 {
		fmt.Println("(no clients enrolled)")
		return nil
	}
	fmt.Printf("%-16s %-20s %-9s %-5s %s\n", "NAME", "SOURCE", "STATE", "CRED", "DETAIL")
	for _, c := range cfg.Clients {
		state := "enabled"
		if c.Disabled {
			state = "DISABLED"
		}
		cred, detail := "key", keyFingerprint(c.Key)
		if c.IsPubkey() {
			cred = "pubkey"
			detail = fmt.Sprintf("%s mac=%s", shortID(c.Pubkey), firstNonEmpty(c.MAC, "-"))
			if c.Remark != "" {
				detail += "  " + c.Remark
			}
		}
		fmt.Printf("%-16s %-20s %-9s %-5s %s\n", c.Name, c.IP, state, cred, detail)
	}
	return nil
}

// shortID shortens a certificate id for display; the full value stays in the
// config for audit.
func shortID(id string) string {
	if len(id) <= 12 {
		return id
	}
	return id[:12]
}

// SetClientEnabled pauses (disable) or restores (enable) a client without
// touching its key. Disabling takes effect immediately: the running daemon
// hot-reloads config, so login and in-flight sessions for it stop, and the
// firewall drops its source IP.
func SetClientEnabled(name string, enabled bool) error {
	if name == "" {
		return fmt.Errorf("--name is required")
	}
	dd := DataDir()
	cfg, err := LoadConfig(ConfigPath(dd))
	if err != nil {
		return err
	}
	found := false
	for i := range cfg.Clients {
		if strings.EqualFold(cfg.Clients[i].Name, name) {
			cfg.Clients[i].Disabled = !enabled
			found = true
		}
	}
	if !found {
		return fmt.Errorf("no client named %q", name)
	}
	if err := SaveConfig(ConfigPath(dd), cfg); err != nil {
		return err
	}
	if enabled {
		fmt.Printf("enabled client %q\n", name)
	} else {
		fmt.Printf("disabled client %q (key kept; enable to restore)\n", name)
	}
	firewallHint()
	return nil
}

// AddDenyIP adds an IP or CIDR to the denylist. Deny wins over every allow rule
// (including a "0.0.0.0"/"any" wildcard client): the source is refused at the app
// layer and blocked at the firewall. Hot-reloaded by the running daemon.
func AddDenyIP(rule string) error {
	rule = strings.TrimSpace(rule)
	if rule == "" {
		return fmt.Errorf("usage: remoted deny add <ip|cidr>")
	}
	dd := DataDir()
	cfg, err := LoadConfig(ConfigPath(dd))
	if err != nil {
		return fmt.Errorf("no config (run `remoted install` first): %w", err)
	}
	for _, d := range cfg.DenyIPs {
		if strings.EqualFold(strings.TrimSpace(d), rule) {
			fmt.Printf("already denied: %s\n", rule)
			return nil
		}
	}
	cfg.DenyIPs = append(cfg.DenyIPs, rule)
	if err := SaveConfig(ConfigPath(dd), cfg); err != nil {
		return err
	}
	fmt.Printf("denied %s (%d total); deny wins over all allow rules\n", rule, len(cfg.DenyIPs))
	firewallHint()
	return nil
}

// RemoveDenyIP drops an entry from the denylist.
func RemoveDenyIP(rule string) error {
	rule = strings.TrimSpace(rule)
	dd := DataDir()
	cfg, err := LoadConfig(ConfigPath(dd))
	if err != nil {
		return err
	}
	var kept []string
	found := false
	for _, d := range cfg.DenyIPs {
		if strings.EqualFold(strings.TrimSpace(d), rule) {
			found = true
			continue
		}
		kept = append(kept, d)
	}
	if !found {
		fmt.Printf("not in denylist: %s\n", rule)
		return nil
	}
	cfg.DenyIPs = kept
	if err := SaveConfig(ConfigPath(dd), cfg); err != nil {
		return err
	}
	fmt.Printf("removed %s from denylist (%d left)\n", rule, len(cfg.DenyIPs))
	firewallHint()
	return nil
}

// ListDenyIPs prints the denylist.
func ListDenyIPs() error {
	cfg, err := LoadConfig(ConfigPath(DataDir()))
	if err != nil {
		return err
	}
	if len(cfg.DenyIPs) == 0 {
		fmt.Println("(denylist empty)")
		return nil
	}
	fmt.Printf("denylist (%d) — deny wins over all allow rules:\n", len(cfg.DenyIPs))
	for _, d := range cfg.DenyIPs {
		fmt.Printf("  %s\n", d)
	}
	return nil
}

func keyFingerprint(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])[:12]
}

func hostnameOr() string {
	h, err := os.Hostname()
	if err != nil {
		return "<hostname>"
	}
	return h
}

// firstNonEmpty prefers a non-blank override over an existing value.
func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
