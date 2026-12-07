package proto

import (
	"bytes"
	"crypto/ed25519"
	"testing"
)

// The Ed25519 identity primitives are the foundation of the certificate-based
// auth: the client signs every request with a private key that never leaves
// its machine, and the server only ever holds public keys. These tests pin the
// round trip and every way a signature must be rejected.

func testIdentity(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := GenerateIdentity()
	if err != nil {
		t.Fatalf("GenerateIdentity: %v", err)
	}
	return pub, priv
}

func TestIdentityRoundTrip(t *testing.T) {
	pub, priv := testIdentity(t)

	privEnc := EncodePrivKey(priv)
	pubEnc := EncodePubKey(pub)

	priv2, err := DecodePrivKey(privEnc)
	if err != nil {
		t.Fatalf("DecodePrivKey: %v", err)
	}
	pub2, err := DecodePubKey(pubEnc)
	if err != nil {
		t.Fatalf("DecodePubKey: %v", err)
	}
	if EncodePrivKey(priv2) != privEnc || EncodePubKey(pub2) != pubEnc {
		t.Fatal("key encoding is not stable across a round trip")
	}
	// The private key carries the public half; both must agree.
	if !bytes.Equal(ed25519.PrivateKey(priv2).Public().(ed25519.PublicKey), pub2) {
		t.Fatal("private key's embedded public half does not match the public key")
	}
}

func TestSignIDVerifyRoundTrip(t *testing.T) {
	pub, priv := testIdentity(t)
	sig := SignID(priv, "POST", "/login", "1700000000", "aa", []byte(`{"x":1}`))
	if sig == "" {
		t.Fatal("empty signature")
	}
	if !VerifyID(pub, "POST", "/login", "1700000000", "aa", []byte(`{"x":1}`), sig) {
		t.Fatal("valid signature rejected")
	}
}

func TestVerifyIDRejectsWrongKey(t *testing.T) {
	_, priv := testIdentity(t)
	otherPub, _ := testIdentity(t)
	sig := SignID(priv, "POST", "/login", "1", "n", nil)
	if VerifyID(otherPub, "POST", "/login", "1", "n", nil, sig) {
		t.Fatal("signature verified under a foreign public key")
	}
}

// Every covered element is load-bearing: change any one of them and the
// signature must stop verifying.
func TestVerifyIDRejectsTampering(t *testing.T) {
	pub, priv := testIdentity(t)
	body := []byte(`{"cmd":"whoami"}`)
	sig := SignID(priv, "POST", "/run", "1700000000", "nonce1", body)

	cases := []struct {
		name   string
		method string
		path   string
		ts     string
		nonce  string
		body   []byte
	}{
		{"method", "GET", "/run", "1700000000", "nonce1", body},
		{"path", "POST", "/fs/cat", "1700000000", "nonce1", body},
		{"ts", "POST", "/run", "1700000001", "nonce1", body},
		{"nonce", "POST", "/run", "1700000000", "nonce2", body},
		{"body", "POST", "/run", "1700000000", "nonce1", []byte(`{"cmd":"id"}`)},
	}
	for _, c := range cases {
		if VerifyID(pub, c.method, c.path, c.ts, c.nonce, c.body, sig) {
			t.Errorf("tampered %s still verified", c.name)
		}
	}
}

func TestVerifyIDRejectsMalformedSig(t *testing.T) {
	pub, priv := testIdentity(t)
	sig := SignID(priv, "POST", "/login", "1", "n", nil)

	for _, bad := range []string{
		"", "zz", "abc", sig[:len(sig)-1], sig + "00",
	} {
		if VerifyID(pub, "POST", "/login", "1", "n", nil, bad) {
			t.Errorf("malformed signature %q accepted", bad)
		}
	}
}

func TestDecodeKeysRejectGarbage(t *testing.T) {
	if _, err := DecodePrivKey("!!!not base64!!!"); err == nil {
		t.Error("DecodePrivKey accepted non-base64")
	}
	if _, err := DecodePrivKey(EncodePrivKey(make([]byte, 32))); err == nil {
		t.Error("DecodePrivKey accepted a 32-byte private key")
	}
	if _, err := DecodePubKey("!!!"); err == nil {
		t.Error("DecodePubKey accepted non-base64")
	}
	if _, err := DecodePubKey(EncodePubKey(make([]byte, 16))); err == nil {
		t.Error("DecodePubKey accepted a 16-byte public key")
	}
}

func TestGenerateIdentityIsUnique(t *testing.T) {
	p1, _ := testIdentity(t)
	p2, _ := testIdentity(t)
	if string(p1) == string(p2) {
		t.Fatal("two generated identities are identical")
	}
}
