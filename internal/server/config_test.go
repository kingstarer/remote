package server

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"remote/internal/proto"
)

// A client entry has two credential shapes during the transition to
// certificate auth. The config must stay safe on disk: a certificate entry
// carries only public information (public key, MAC, ids), so a leaked config
// reveals nothing usable.

func TestClientConfigRoundTrip(t *testing.T) {
	pub, _, err := proto.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	c := Client{
		Name:   "ai1",
		IP:     "192.0.2.135",
		Pubkey: proto.EncodePubKey(pub),
		MAC:    "00-00-5E-00-53-2A",
		Remark: "AI 工作机",
	}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var got Client
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Pubkey != c.Pubkey || got.MAC != c.MAC ||
		got.Remark != c.Remark || got.IP != c.IP || got.Name != c.Name {
		t.Fatalf("round trip lost fields: %+v", got)
	}
	// A certificate entry must not write a key field at all.
	if strings.Contains(string(b), `"key"`) {
		t.Fatalf("cert entry serialized a key field: %s", b)
	}
}

func TestClientIsPubkey(t *testing.T) {
	pub, _, _ := proto.GenerateIdentity()
	cert := Client{Name: "ai1", Pubkey: proto.EncodePubKey(pub)}
	if !cert.IsPubkey() {
		t.Error("entry with a public key is not classified as certificate auth")
	}
	legacy := Client{Name: "old-hub", Key: "some-secret"}
	if legacy.IsPubkey() {
		t.Error("legacy key entry misclassified as certificate auth")
	}
	empty := Client{Name: "nothing"}
	if empty.IsPubkey() {
		t.Error("entry with neither credential classified as certificate auth")
	}
}

func TestClientPubKeyBytes(t *testing.T) {
	pub, _, _ := proto.GenerateIdentity()
	c := Client{Pubkey: proto.EncodePubKey(pub)}
	got, err := c.PubKeyBytes()
	if err != nil {
		t.Fatalf("PubKeyBytes: %v", err)
	}
	if !bytes.Equal(got, pub) {
		t.Fatal("public key changed through the config")
	}
	if _, err := (Client{Pubkey: "!!!"}).PubKeyBytes(); err == nil {
		t.Error("garbage public key accepted")
	}
	if _, err := (Client{Key: "legacy"}).PubKeyBytes(); err == nil {
		t.Error("legacy entry reported a certificate public key")
	}
}
