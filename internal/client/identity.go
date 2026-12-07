package client

import (
	"crypto/ed25519"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	"remote/internal/proto"
)

// The identity key is the only secret this machine holds, and it is born here:
// `remote keygen` generates it locally and it never leaves except as a public
// key. The server has never seen it, so nothing the server stores — config,
// backups, a full compromise — can impersonate this machine. Requests are
// signed with it; the server verifies with the public key carried in the
// certificate it issued for that public key.

// defaultIdentityPath is where the identity key lives unless overridden.
func defaultIdentityPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".remote", "id.key")
}

// SaveIdentityKey writes the private key owner-only. It refuses to overwrite an
// existing key unless force is set: silently replacing it would strand the
// machine (its certificate no longer matches) with no way back.
func SaveIdentityKey(path string, priv ed25519.PrivateKey, force bool) error {
	if path == "" {
		path = defaultIdentityPath()
	}
	if _, err := os.Stat(path); err == nil && !force {
		return fmt.Errorf("%s already exists — refusing to replace your identity (delete it deliberately, or pass --force and get a new certificate)", path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(proto.EncodePrivKey(priv)), 0o600)
}

// LoadIdentityKey reads the identity key from path ("" = the default).
func LoadIdentityKey(path string) (ed25519.PrivateKey, error) {
	if path == "" {
		path = defaultIdentityPath()
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("no identity key at %s (run `remote keygen` on this machine first): %w", path, err)
	}
	key, err := proto.DecodePrivKey(strings.TrimSpace(string(b)))
	if err != nil {
		return nil, fmt.Errorf("identity key at %s is damaged: %w", path, err)
	}
	return key, nil
}

// PubkeyOf returns the transport form of a private key's public half. A login
// offers exactly this, so the server can find the entry that enrolled it.
func PubkeyOf(priv ed25519.PrivateKey) string {
	return proto.EncodePubKey(priv.Public().(ed25519.PublicKey))
}

// NewIdentity mints a key pair and saves the private half.
func NewIdentity(path string, force bool) (ed25519.PublicKey, error) {
	pub, priv, err := proto.GenerateIdentity()
	if err != nil {
		return nil, err
	}
	if err := SaveIdentityKey(path, priv, force); err != nil {
		return nil, err
	}
	return pub, nil
}

// LocalAddresses lists this machine's non-loopback IPv4 addresses with their
// MACs, so `remote keygen` can print exactly the pair the operator must copy
// into `remoted cert issue`. Only the server's view matters, so every
// candidate is printed rather than guessing one.
func LocalAddresses() []string {
	var out []string
	ifaces, err := net.Interfaces()
	if err != nil {
		return out
	}
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		mac := ifi.HardwareAddr.String()
		norm, ok := proto.NormalizeMAC(mac)
		if !ok {
			continue // no usable MAC: nothing to bind, so nothing to copy
		}
		mac = norm
		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			v4 := ipnet.IP.To4()
			if v4 == nil {
				continue
			}
			out = append(out, fmt.Sprintf("%-15s %s", v4.String(), mac))
		}
	}
	return out
}
