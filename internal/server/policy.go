package server

import "fmt"

// Auth policy switches. Both live in config.json, so the running daemon picks
// them up through the same mtime hot-reload as everything else, and both
// default to off — an existing install keeps working until an operator opts in.
//
//   RequirePubkey: refuse the shared-key login entirely. This is the end state
//     of the migration: with it on, the only way in is a key pair whose public
//     half the operator enrolled, so no client machine holds a credential the
//     server also knows.
//   RequireMAC:  refuse an entry that is not bound to a MAC. Where every client
//     sits on the same LAN this is worth having: it is what stops a machine
//     that took over the same static IP from being admitted.

// liveRequirePubkey reports the public-key-only policy, hot-reloading the config
// first so a `remoted auth require on` on disk takes effect without a restart.
func (s *Server) liveRequirePubkey() bool {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	s.reloadLocked()
	return s.cfg.RequirePubkey
}

// liveRequireMAC reports the MAC-binding policy, hot-reloading first.
func (s *Server) liveRequireMAC() bool {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	s.reloadLocked()
	return s.cfg.RequireMAC
}

// SetRequirePubkey flips the public-key-only switch. dataDir "" means the real one.
func SetRequirePubkey(on bool, dataDir string) error {
	return setPolicy(dataDir, func(c *Config) { c.RequirePubkey = on }, "requirePubkey", on,
		"public-key auth is now the ONLY way in; shared-key logins are refused with 401/pubkey_required",
		"shared-key logins are accepted again (public-key clients are unaffected)")
}

// SetRequireMAC flips the MAC-binding switch.
func SetRequireMAC(on bool, dataDir string) error {
	return setPolicy(dataDir, func(c *Config) { c.RequireMAC = on }, "requireMac", on,
		"clients must now be bound to a MAC; an entry without one is refused with 401/mac_required (re-enroll it with --mac)",
		"clients without a MAC binding are accepted again")
}

// setPolicy is the shared read-modify-write behind both switches. It writes the
// config and says what changed; the running daemon picks it up on its next
// mtime check, so there is no IPC surface to keep in sync.
func setPolicy(dataDir string, apply func(*Config), field string, on bool, onMsg, offMsg string) error {
	dd := dataDir
	if dd == "" {
		dd = DataDir()
	}
	cfgPath := ConfigPath(dd)
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		return fmt.Errorf("no config (run `remoted install` first): %w", err)
	}
	apply(&cfg)
	if err := SaveConfig(cfgPath, cfg); err != nil {
		return err
	}
	msg := offMsg
	if on {
		msg = onMsg
	}
	fmt.Printf("%s = %v: %s\n", field, on, msg)
	return nil
}

// PrintPolicy reports both switches, so an operator can see how this server
// admits clients before changing anything.
func PrintPolicy(dataDir string) error {
	dd := dataDir
	if dd == "" {
		dd = DataDir()
	}
	cfg, err := LoadConfig(ConfigPath(dd))
	if err != nil {
		return err
	}
	fmt.Printf("requirePubkey: %-5v  (true => only public-key auth is accepted)\n", cfg.RequirePubkey)
	fmt.Printf("requireMac:    %-5v  (true => clients must be bound to a MAC)\n", cfg.RequireMAC)
	return nil
}
