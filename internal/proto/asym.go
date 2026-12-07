package proto

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// Ed25519 identity primitives.
//
// The design rule this file exists to serve: the private key is generated on
// the client and never leaves it. The server is told only the public key, so
// it can verify signatures but cannot produce one — a leaked server config
// cannot impersonate any client. Signatures and certificates are public
// information; the only secret anywhere is the client's own private key.

// GenerateIdentity mints a fresh Ed25519 key pair.
func GenerateIdentity() (ed25519.PublicKey, ed25519.PrivateKey, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	return pub, priv, nil
}

// EncodePrivKey returns base64 of the 64-byte private key (seed + public half).
func EncodePrivKey(k ed25519.PrivateKey) string {
	return base64.StdEncoding.EncodeToString(k)
}

// DecodePrivKey parses what EncodePrivKey produced.
func DecodePrivKey(s string) (ed25519.PrivateKey, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return nil, errors.New("private key is not valid base64")
	}
	if len(b) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("private key has wrong length %d (want %d)", len(b), ed25519.PrivateKeySize)
	}
	return ed25519.PrivateKey(b), nil
}

// EncodePubKey returns base64 of the 32-byte public key.
func EncodePubKey(k ed25519.PublicKey) string {
	return base64.StdEncoding.EncodeToString(k)
}

// DecodePubKey parses what EncodePubKey produced.
func DecodePubKey(s string) (ed25519.PublicKey, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return nil, errors.New("public key is not valid base64")
	}
	if len(b) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("public key has wrong length %d (want %d)", len(b), ed25519.PublicKeySize)
	}
	return ed25519.PublicKey(b), nil
}

// SignID signs the canonical request string with the client's identity key.
// It covers exactly the same bytes as the legacy HMAC Sign(), so timestamp,
// nonce and body hashing behave identically across both schemes.
func SignID(priv ed25519.PrivateKey, method, path, ts, nonce string, body []byte) string {
	return SignIDSum(priv, method, path, ts, nonce, BodySum(body))
}

// SignIDSum is SignID over a body digest.
func SignIDSum(priv ed25519.PrivateKey, method, path, ts, nonce, sum string) string {
	return hex.EncodeToString(ed25519.Sign(priv, []byte(CanonicalSum(method, path, ts, nonce, sum))))
}

// VerifyID checks an identity signature in constant time. Anything malformed
// (wrong key size, non-hex signature, wrong signature length) is a plain false.
func VerifyID(pub ed25519.PublicKey, method, path, ts, nonce string, body []byte, sigHex string) bool {
	return VerifyIDSum(pub, method, path, ts, nonce, BodySum(body), sigHex)
}

// VerifyIDSum is VerifyID over a body digest.
func VerifyIDSum(pub ed25519.PublicKey, method, path, ts, nonce, sum, sigHex string) bool {
	if len(pub) != ed25519.PublicKeySize {
		return false
	}
	sig, err := hex.DecodeString(strings.TrimSpace(sigHex))
	if err != nil {
		return false
	}
	return ed25519.Verify(pub, []byte(CanonicalSum(method, path, ts, nonce, sum)), sig)
}
