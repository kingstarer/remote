package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"remote/internal/proto"
)

func TestIPRuleMatches(t *testing.T) {
	cases := []struct {
		rule, ip string
		want     bool
	}{
		{"192.0.2.135", "192.0.2.135", true},
		{"192.0.2.135", "192.0.2.136", false},
		{"192.0.2.0/24", "192.0.2.99", true},
		{"192.0.2.0/24", "198.51.100.1", false},
		{"any", "1.2.3.4", true},
		{"ANY", "1.2.3.4", true},
		{"", "9.9.9.9", true},
		{"  ", "9.9.9.9", true},
		{"0.0.0.0", "192.0.2.137", true}, // no IP restriction: key-only
		{"0.0.0.0", "8.8.8.8", true},     // even off-subnet
		{"0.0.0.0/0", "192.168.1.9", true},
		{"not-a-cidr/xx", "1.1.1.1", false},
		{"10.0.0.5", "not-an-ip", false},
	}
	for _, c := range cases {
		if got := ipRuleMatches(c.rule, c.ip); got != c.want {
			t.Errorf("ipRuleMatches(%q,%q)=%v want %v", c.rule, c.ip, got, c.want)
		}
	}
}

func TestKeyBytes(t *testing.T) {
	if _, ok := (Client{Key: ""}).keyBytes(); ok {
		t.Error("empty key should be rejected")
	}
	b, ok := (Client{Key: "test-shared-key"}).keyBytes()
	if !ok || string(b) != "test-shared-key" {
		t.Errorf("keyBytes=%q ok=%v", b, ok)
	}
}

func TestPsEscapeSingle(t *testing.T) {
	if got := psEscapeSingle("a'b'c"); got != "a''b''c" {
		t.Errorf("psEscapeSingle got %q", got)
	}
	if got := psEscapeSingle(`D:\path\file.txt`); got != `D:\path\file.txt` {
		t.Errorf("plain path altered: %q", got)
	}
}

func TestCapBuffer(t *testing.T) {
	var c capBuffer
	c.cap = 4
	n, _ := c.Write([]byte("abcdef"))
	if n != 6 {
		t.Errorf("Write should report all bytes consumed, got %d", n)
	}
	if string(c.Bytes()) != "abcd" {
		t.Errorf("capped bytes = %q want abcd", c.Bytes())
	}
	if !c.truncated {
		t.Error("truncated flag not set")
	}

	var d capBuffer
	d.cap = 100
	d.Write([]byte("hi"))
	if d.truncated || string(d.Bytes()) != "hi" {
		t.Error("small write should not truncate")
	}
}

func TestBuildScript(t *testing.T) {
	s := buildScript(proto.RunRequest{Cmd: "Get-Location", Cwd: `D:\code\myproject`})
	if !strings.Contains(s, "Set-Location -LiteralPath 'D:\\code\\myproject'") {
		t.Errorf("cwd not set in script:\n%s", s)
	}
	if !strings.Contains(s, "Get-Location") {
		t.Error("cmd missing from script")
	}
	if !strings.Contains(s, "OutputEncoding") {
		t.Error("prelude (UTF-8) missing")
	}
	j := buildScript(proto.RunRequest{Cmd: "Get-Item x", Format: "json"})
	if !strings.Contains(j, "ConvertTo-Json") {
		t.Error("--json should append ConvertTo-Json")
	}
}

func TestDecodeText(t *testing.T) {
	utf8bom := append([]byte{0xEF, 0xBB, 0xBF}, []byte("hello")...)
	if txt, enc := decodeText(utf8bom); txt != "hello" || enc != "utf-8-bom" {
		t.Errorf("utf-8-bom: %q %q", txt, enc)
	}
	if txt, enc := decodeText([]byte("plain text")); txt != "plain text" || enc != "utf-8" {
		t.Errorf("utf-8: %q %q", txt, enc)
	}
	u16le := []byte{0xFF, 0xFE, 'h', 0, 'i', 0}
	if txt, enc := decodeText(u16le); txt != "hi" || enc != "utf-16le" {
		t.Errorf("utf-16le: %q %q", txt, enc)
	}
	u16be := []byte{0xFE, 0xFF, 0, 'h', 0, 'i'}
	if txt, enc := decodeText(u16be); txt != "hi" || enc != "utf-16be" {
		t.Errorf("utf-16be: %q %q", txt, enc)
	}
}

func TestAtomicWrite(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "a.txt")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(p, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "hello" {
		t.Errorf("content = %q", b)
	}
	// Overwrite replaces content atomically.
	if err := atomicWrite(p, []byte("world!")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "world!" {
		t.Errorf("overwrite content = %q", b)
	}
}

// The benchmarks below back the decision not to cache either of these calls:
// each is a rounding error next to the request that triggers it, while the cache
// would have to be invalidated on every config reload to stay correct.
func BenchmarkIPRuleMatchesExact(b *testing.B) {
	for i := 0; i < b.N; i++ {
		if !ipRuleMatches("192.0.2.135", "192.0.2.135") {
			b.Fatal("exact rule did not match")
		}
	}
}

func BenchmarkIPRuleMatchesCIDR(b *testing.B) {
	for i := 0; i < b.N; i++ {
		if !ipRuleMatches("192.0.2.0/24", "192.0.2.99") {
			b.Fatal("CIDR rule did not match")
		}
	}
}

// The hot-reload check stats config.json on every call, so its cost decides
// whether throttling it is worth the delay it would add to a revocation.
func BenchmarkOsStatConfig(b *testing.B) {
	p := filepath.Join(b.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := os.Stat(p); err != nil {
			b.Fatal(err)
		}
	}
}
