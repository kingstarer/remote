package server

import (
	"errors"
	"fmt"
	"strings"
)

// Pause is the "stop taking new work" switch, distinct from `stop` (which ends
// the process and its jobs). It matters when a human needs to do something on
// the machine mid-session — reboot it, patch it — while an agent keeps polling:
// the daemon stays up (ping answers, sessions can be cleaned up), but every
// new unit of work is refused with 503 + code "paused" instead of running
// against a machine that is about to change under it.
//
// The state lives in config.json, which the running daemon already hot-reloads
// by mtime — so pausing is a config write, not a new IPC surface.

// livePaused reports whether new work is paused, hot-reloading the config first
// so a `remoted pause` on disk takes effect without restarting the daemon.
func (s *Server) livePaused() bool {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	s.reloadLocked()
	return s.cfg.Paused
}

// SetPaused turns the global switch on/off. dataDir "" means the real one.
func SetPaused(paused bool, dataDir string) error {
	dd := dataDir
	if dd == "" {
		dd = DataDir()
	}
	cfgPath := ConfigPath(dd)
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		return fmt.Errorf("no config (run `remoted install` first): %w", err)
	}
	cfg.Paused = paused
	if err := SaveConfig(cfgPath, cfg); err != nil {
		return err
	}
	if paused {
		fmt.Println("paused: new requests are refused with 503/paused (running jobs are untouched; `remoted resume` to undo)")
	} else {
		fmt.Println("resumed: new requests are accepted again")
	}
	return nil
}

// SetClientPaused is the per-machine form: it reuses the existing disable flag,
// so exactly one client is cut off (its logins and live sessions stop) and the
// rest of the fleet keeps working.
func SetClientPaused(name string, paused bool, dataDir string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("client name is required")
	}
	dd := dataDir
	if dd == "" {
		dd = DataDir()
	}
	cfgPath := ConfigPath(dd)
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		return fmt.Errorf("no config (run `remoted install` first): %w", err)
	}
	found := false
	for i := range cfg.Clients {
		if strings.EqualFold(cfg.Clients[i].Name, name) {
			cfg.Clients[i].Disabled = paused
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("no client named %q", name)
	}
	// A disabled client must also drop out of the firewall's allow list; the
	// rebuild is best-effort like everywhere else.
	if err := SaveConfig(cfgPath, cfg); err != nil {
		return err
	}
	if paused {
		fmt.Printf("paused client %q (its logins and live sessions stop; `remoted resume %s` to undo)\n", name, name)
	} else {
		fmt.Printf("resumed client %q\n", name)
	}
	firewallHint()
	return nil
}

// PrintPauseStatus reports the switches a person needs before deciding whether
// it is safe to touch the machine.
func PrintPauseStatus(dataDir string) error {
	dd := dataDir
	if dd == "" {
		dd = DataDir()
	}
	cfg, err := LoadConfig(ConfigPath(dd))
	if err != nil {
		return err
	}
	if cfg.Paused {
		fmt.Println("paused:  YES (new requests are refused with 503/paused)")
	} else {
		fmt.Println("paused:  no")
	}
	var off []string
	for _, c := range cfg.Clients {
		if c.Disabled {
			off = append(off, c.Name)
		}
	}
	if len(off) > 0 {
		fmt.Printf("paused clients: %s\n", strings.Join(off, ", "))
	}
	return nil
}
