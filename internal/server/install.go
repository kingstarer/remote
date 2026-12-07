package server

import (
	"fmt"
	"os"
	"strings"

	"remote/internal/proto"
)

// InitOpts parameterizes `remoted init`.
type InitOpts struct {
	ClientIP     string // the LAN IP allowed to connect (exact, CIDR, or any)
	ClientName   string // label for that client in config
	ClientPubkey string // that client's public key; enrolls it without minting any secret
	ClientMAC    string // optional MAC binding for that client
	Listen       string // listen address; "" => default
	Force        bool   // overwrite an existing config
}

// Init creates the data directory, writes config.json, and enrolls the first
// client. That is all it does, deliberately.
//
// Everything that changes *the machine* rather than this program's own state
// lives in scripts/windows/install.ps1 instead: copying the binary into %ProgramData%,
// registering the logon and watchdog tasks, tightening the config ACL, and
// opening the firewall. Two reasons:
//
//   - "copies itself into ProgramData" + "registers a logon persistence task" +
//     "edits firewall rules", together in one unsigned, low-prevalence binary, is
//     the shape a static AV model scores as a dropper. This binary was in fact
//     quarantined as Trojan:Win32/Bearfoos.A!ml, scheduled tasks and all. Those
//     code paths and their command strings are simply not in the file any more.
//   - An operator can read a PowerShell script before running it as admin. Nobody
//     audits a 10 MB Go binary that way.
func Init(opts InitOpts) error {
	if opts.ClientIP == "" {
		return fmt.Errorf("--client-ip is required (the LAN IP allowed to connect)")
	}
	if opts.ClientName == "" {
		opts.ClientName = "client-a"
	}
	dataDir := DataDir()
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}

	cfgPath := ConfigPath(dataDir)
	cfg := DefaultConfig(dataDir)
	if opts.Listen != "" {
		cfg.Listen = opts.Listen
	}
	if _, err := os.Stat(cfgPath); err == nil && !opts.Force {
		// Keep the existing key; just make sure the client is present.
		existing, err := LoadConfig(cfgPath)
		if err != nil {
			return err
		}
		cfg = existing
	}

	// Enroll the first client. With a public key this mints nothing at all: the
	// machine generated its own key pair and only its public half arrives here,
	// so the bootstrap never produces a secret that has to be transported.
	var normMAC string
	if opts.ClientPubkey != "" {
		if _, derr := proto.DecodePubKey(opts.ClientPubkey); derr != nil {
			return fmt.Errorf("--client-pubkey: %w", derr)
		}
		if strings.TrimSpace(opts.ClientMAC) != "" {
			m, ok := proto.NormalizeMAC(opts.ClientMAC)
			if !ok {
				return fmt.Errorf("--client-mac %q is not a MAC address (expected 12 hex digits)", opts.ClientMAC)
			}
			normMAC = m
		}
	}
	key := ""
	freshKey := false
	if opts.ClientPubkey == "" {
		// Shared-key fallback, kept only for the transition.
		var kerr error
		if key, kerr = NewKey(); kerr != nil {
			return kerr
		}
		freshKey = true
	}
	found := false
	for i := range cfg.Clients {
		if cfg.Clients[i].Name == opts.ClientName {
			cfg.Clients[i].IP = opts.ClientIP
			if opts.ClientPubkey != "" {
				cfg.Clients[i].Pubkey, cfg.Clients[i].MAC, cfg.Clients[i].Key = opts.ClientPubkey, normMAC, ""
			} else {
				key = cfg.Clients[i].Key // keep the existing key for this client
				freshKey = false
			}
			found = true
			break
		}
	}
	if !found {
		cfg.Clients = append(cfg.Clients, Client{
			Name: opts.ClientName, IP: opts.ClientIP,
			Key: key, Pubkey: opts.ClientPubkey, MAC: normMAC,
		})
	}
	if err := SaveConfig(cfgPath, cfg); err != nil {
		return err
	}

	fmt.Printf("Config written: %s\n", cfgPath)
	fmt.Printf("Listen: %s   Allowed client: %s (%s)\n", cfg.Listen, opts.ClientName, opts.ClientIP)
	switch {
	case opts.ClientPubkey != "":
		shownMAC := normMAC
		if shownMAC == "" {
			shownMAC = "(none)"
		}
		fmt.Printf("Enrolled by public key (mac %s). Nothing secret was created or printed.\n", shownMAC)
		fmt.Printf("On that machine:  remote --server <name> login --save\n")
	case freshKey:
		fmt.Println("\n=== CLIENT KEY (shown once — copy it to the client now) ===")
		fmt.Println(key)
		fmt.Println("==========================================================")
		fmt.Println("This is the shared-key path (also supported long term). Prefer --client-pubkey when the client can run keygen first.")
	default:
		fmt.Println("\nExisting key for this client was kept (not reprinted).")
	}
	return nil
}

// firewallHint is printed after any command that changes who may connect. The
// daemon does not touch the firewall itself — see the Init comment — so the rule
// only follows the client list once somebody runs the sync script.
func firewallHint() {
	fmt.Println("\nnote: the inbound firewall rule was NOT changed; this program does not edit it.")
	fmt.Println("      to bring it back in step with the client list, run as admin:")
	fmt.Println("        pwsh -File <skill>\\scripts\\sync-firewall.ps1")
}
