// Package proto holds the wire contract shared by remoted (server) and remote
// (client): the request/response types and the HMAC request-signing scheme.
// Keeping it in one package is deliberate — the canonical string and the KDF
// must be byte-identical on both ends, and the surest way to guarantee that is
// to have exactly one implementation.
package proto

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// Header names carried on every request.
const (
	HdrTs    = "X-Rmt-Ts"    // unix seconds, decimal
	HdrNonce = "X-Rmt-Nonce" // 16 random bytes, hex
	HdrSig   = "X-Rmt-Sig"   // hex HMAC-SHA256 over the canonical string
	HdrToken = "X-Rmt-Token" // session token id (empty on /login)
	HdrVer   = "X-Rmt-Ver"   // client protocol version, informational

	// HdrBodySha256 carries the body digest on a streamed upload, where the
	// server must authenticate before it has the body. See Canonical.
	HdrBodySha256 = "X-Rmt-Body-Sha256"
)

// ProtoVersion bumps if the canonical string or KDF ever changes.
const ProtoVersion = "1"

// Version is the tool's release version, shared by the client (`remote version`)
// and the server (/ping), so both report the same number from one source.
const Version = "0.1.0"

// SkewSeconds is how far a request timestamp may sit from the server clock in
// either direction before it is rejected as stale (replay window bound).
const SkewSeconds = 120

// Canonical builds the string that both sides feed into HMAC. Order and the
// newline separators are part of the contract; do not reorder.
//
//	METHOD \n PATH(with raw query) \n TS \n NONCE \n hex(sha256(body))
//
// The body enters only as its digest, never as raw bytes. That is what makes a
// streamed upload possible without a new signing scheme: the client announces
// the digest in HdrBodySha256 and signs CanonicalSum over it, which is the same
// string Canonical produces for that body, so the server can authenticate the
// request before reading the body and check the bytes against the digest as
// they arrive.
func Canonical(method, path, ts, nonce string, body []byte) string {
	return CanonicalSum(method, path, ts, nonce, BodySum(body))
}

// CanonicalSum is Canonical for a caller that has the body's digest rather than
// the body. sum must be lowercase hex, exactly as BodySum returns it; any other
// spelling yields a different string and the signature will not verify.
func CanonicalSum(method, path, ts, nonce, sum string) string {
	return method + "\n" + path + "\n" + ts + "\n" + nonce + "\n" + sum
}

// BodySum is the lowercase hex SHA-256 that the canonical string carries.
func BodySum(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// Sign returns the hex HMAC-SHA256 of the canonical string under key.
func Sign(key []byte, method, path, ts, nonce string, body []byte) string {
	return SignSum(key, method, path, ts, nonce, BodySum(body))
}

// SignSum is Sign over a body digest.
func SignSum(key []byte, method, path, ts, nonce, sum string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(CanonicalSum(method, path, ts, nonce, sum)))
	return hex.EncodeToString(mac.Sum(nil))
}

// Verify checks sigHex against a freshly computed signature in constant time.
func Verify(key []byte, method, path, ts, nonce string, body []byte, sigHex string) bool {
	return VerifySum(key, method, path, ts, nonce, BodySum(body), sigHex)
}

// VerifySum is Verify over a body digest.
func VerifySum(key []byte, method, path, ts, nonce, sum, sigHex string) bool {
	want, err := hex.DecodeString(sigHex)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(CanonicalSum(method, path, ts, nonce, sum)))
	return hmac.Equal(want, mac.Sum(nil))
}

// DeriveTokenSecret produces the per-session signing key from the client's
// shared key plus the server-issued (tokenId, salt). It is a one-way KDF: the
// derived secret travels nowhere on the wire — both ends compute it locally —
// and it cannot be run backwards to recover the shared key. That is what lets
// the login response (which carries tokenId and salt in the clear) be safe over
// plaintext HTTP: a sniffer learns the public salt but never a usable secret.
func DeriveTokenSecret(masterKey []byte, tokenId, salt string) []byte {
	mac := hmac.New(sha256.New, masterKey)
	mac.Write([]byte("remote-token-v" + ProtoVersion + "|" + tokenId + "|" + salt))
	return mac.Sum(nil)
}
