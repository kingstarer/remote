package client

import "testing"

func TestSessionRoundTrip(t *testing.T) {
	s := Session{
		TokenId:   "abc123",
		Secret:    "c2VjcmV0Ynl0ZXM=",
		Addr:      "192.0.2.95:9135",
		Hostname:  "WINHOST01",
		AbsExpiry: "2026-09-16T10:00:00+08:00",
	}
	blob := s.Encode()
	got, err := DecodeSession(blob)
	if err != nil {
		t.Fatalf("decode error: %v", err)
	}
	if got != s {
		t.Fatalf("round-trip mismatch:\n got=%+v\nwant=%+v", got, s)
	}
}

func TestDecodeSessionRejectsGarbage(t *testing.T) {
	if _, err := DecodeSession("!!! not base64 !!!"); err == nil {
		t.Error("invalid base64 blob accepted")
	}
	if _, err := DecodeSession("bm90LWpzb24="); err == nil { // base64("not-json")
		t.Error("non-JSON blob accepted")
	}
}
