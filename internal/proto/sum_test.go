package proto

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

// A streamed upload signs the digest it announces instead of a body it has not
// sent yet. That is only the same protocol if every digest form produces exactly
// what the body form does; any drift would let one path accept a signature the
// other rejects.
func TestSumFormsMatchBodyForms(t *testing.T) {
	body := []byte("streamed body")
	raw := sha256.Sum256(body)
	sum := hex.EncodeToString(raw[:])
	const method, path, ts, nonce = "POST", "/fs/upload-stream?path=x", "1700000000", "n1"

	if got := BodySum(body); got != sum {
		t.Fatalf("BodySum = %q, want %q", got, sum)
	}
	if CanonicalSum(method, path, ts, nonce, sum) != Canonical(method, path, ts, nonce, body) {
		t.Fatal("CanonicalSum differs from Canonical over the same body")
	}

	key := []byte("session secret")
	if !Verify(key, method, path, ts, nonce, body, SignSum(key, method, path, ts, nonce, sum)) {
		t.Error("an HMAC signed over the digest does not verify over the body")
	}
	if !VerifySum(key, method, path, ts, nonce, sum, Sign(key, method, path, ts, nonce, body)) {
		t.Error("an HMAC signed over the body does not verify over the digest")
	}

	pub, priv, err := GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyID(pub, method, path, ts, nonce, body, SignIDSum(priv, method, path, ts, nonce, sum)) {
		t.Error("an identity signature over the digest does not verify over the body")
	}
	if !VerifyIDSum(pub, method, path, ts, nonce, sum, SignID(priv, method, path, ts, nonce, body)) {
		t.Error("an identity signature over the body does not verify over the digest")
	}
	if VerifyIDSum(pub, method, path, ts, nonce, BodySum([]byte("other")), SignID(priv, method, path, ts, nonce, body)) {
		t.Error("a signature verified against a different digest")
	}
}
