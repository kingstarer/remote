package proto

import (
	"bytes"
	"strings"
	"testing"
)

func TestSignVerifyRoundTrip(t *testing.T) {
	key := []byte("shared-secret")
	body := []byte(`{"cmd":"Get-Location"}`)
	sig := Sign(key, "POST", "/run", "1730000000", "nonce123", body)

	if !Verify(key, "POST", "/run", "1730000000", "nonce123", body, sig) {
		t.Fatal("valid signature rejected")
	}
	// Every field is bound: flipping any one must break verification.
	cases := []struct {
		name                    string
		key                     []byte
		method, path, ts, nonce string
		body                    []byte
	}{
		{"wrong-key", []byte("other"), "POST", "/run", "1730000000", "nonce123", body},
		{"method", key, "GET", "/run", "1730000000", "nonce123", body},
		{"path", key, "POST", "/other", "1730000000", "nonce123", body},
		{"ts", key, "POST", "/run", "1730000001", "nonce123", body},
		{"nonce", key, "POST", "/run", "1730000000", "nonceXXX", body},
		{"body", key, "POST", "/run", "1730000000", "nonce123", []byte("tampered")},
	}
	for _, c := range cases {
		if Verify(c.key, c.method, c.path, c.ts, c.nonce, c.body, sig) {
			t.Errorf("%s: tampered request verified", c.name)
		}
	}
	if Verify(key, "POST", "/run", "1730000000", "nonce123", body, "not-hex") {
		t.Error("non-hex signature verified")
	}
}

func TestDeriveTokenSecret(t *testing.T) {
	m := []byte("master")
	s1 := DeriveTokenSecret(m, "tok", "salt")
	if !bytes.Equal(s1, DeriveTokenSecret(m, "tok", "salt")) {
		t.Fatal("not deterministic")
	}
	if len(s1) != 32 {
		t.Fatalf("token secret len=%d want 32", len(s1))
	}
	// Any input change must change the derived secret.
	if bytes.Equal(s1, DeriveTokenSecret(m, "tok", "salt2")) {
		t.Error("salt not mixed in")
	}
	if bytes.Equal(s1, DeriveTokenSecret(m, "tok2", "salt")) {
		t.Error("tokenId not mixed in")
	}
	if bytes.Equal(s1, DeriveTokenSecret([]byte("master2"), "tok", "salt")) {
		t.Error("client key not mixed in")
	}
}

func TestCanonicalShape(t *testing.T) {
	c := Canonical("POST", "/run?x=1", "1", "n", []byte("body"))
	if n := strings.Count(c, "\n"); n != 4 {
		t.Fatalf("canonical should be 5 lines (4 newlines), got %d: %q", n, c)
	}
	if !strings.HasPrefix(c, "POST\n/run?x=1\n1\nn\n") {
		t.Fatalf("canonical prefix wrong: %q", c)
	}
	// Different body => different last line (body hash).
	if c == Canonical("POST", "/run?x=1", "1", "n", []byte("body2")) {
		t.Error("body not hashed into canonical")
	}
}
