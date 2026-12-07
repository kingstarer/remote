package server

import (
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The MAC check reads the local ARP/neighbour table — never SendARP, which
// blocks for ~15ms on a cache hit and ~3s off-subnet (measured). These tests
// pin the cache contract: one table read serves many lookups, misses are
// cached too (negative caching), a read failure fails closed, and concurrent
// lookups after expiry collapse into a single read.

type tableRow struct {
	ip   string
	mac  string
	alen int // default 6
	typ  uint32
}

// buildIPNetTable lays out a MIB_IPNETTABLE buffer the way Windows returns it:
// a DWORD entry count followed by 24-byte MIB_IPNETROW records.
func buildIPNetTable(rows []tableRow) []byte {
	buf := make([]byte, 4+len(rows)*24)
	putU32(buf, uint32(len(rows)))
	for i, r := range rows {
		off := 4 + i*24
		alen := r.alen
		if alen == 0 && r.mac != "" {
			alen = 6
		}
		putU32(buf[off+4:], uint32(alen))
		if r.mac != "" {
			hw, err := net.ParseMAC(r.mac)
			if err != nil {
				panic(err)
			}
			copy(buf[off+8:], hw)
		}
		if r.ip != "" {
			copy(buf[off+16:], net.ParseIP(r.ip).To4())
		}
		putU32(buf[off+20:], r.typ)
	}
	return buf
}

func putU32(b []byte, v uint32) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
	b[3] = byte(v >> 24)
}

func TestParseIPNetTable(t *testing.T) {
	buf := buildIPNetTable([]tableRow{
		{ip: "192.0.2.135", mac: "00-00-5E-00-53-2A", typ: 3},
		{ip: "192.0.2.1", mac: "00:00:5e:00:53:77", typ: 4},
		{ip: "192.0.2.99", mac: "", alen: 0, typ: 3},                  // no hardware address
		{ip: "192.0.2.98", mac: "AA-BB-CC-DD-EE-FF", typ: 2},          // invalid entry
		{ip: "192.0.2.97", mac: "AA-BB-CC-DD-EE-01", alen: 8, typ: 3}, // wrong addr length
	})
	got := parseIPNetTable(buf)
	if len(got) != 2 {
		t.Fatalf("parsed %d usable entries, want 2: %v", len(got), got)
	}
	if got["192.0.2.135"] != "00-00-5E-00-53-2A" {
		t.Errorf("192.0.2.135 -> %q", got["192.0.2.135"])
	}
	if got["192.0.2.1"] != "00-00-5E-00-53-77" {
		t.Errorf("lowercase/colon MAC not normalized: %q", got["192.0.2.1"])
	}
	for _, absent := range []string{"192.0.2.99", "192.0.2.98", "192.0.2.97"} {
		if _, ok := got[absent]; ok {
			t.Errorf("%s should have been skipped", absent)
		}
	}
}

func TestParseIPNetTableTruncated(t *testing.T) {
	// The count claims three rows but the buffer holds one: parse what is
	// there instead of panicking on a racing table read.
	buf := buildIPNetTable([]tableRow{{ip: "192.0.2.135", mac: "00-00-5E-00-53-2A", typ: 3}})
	putU32(buf, 3)
	got := parseIPNetTable(buf)
	if len(got) != 1 {
		t.Fatalf("truncated table parsed to %v", got)
	}
	if parseIPNetTable(nil) == nil {
		t.Error("nil buffer should parse to an empty map, not nil")
	}
}

func TestARPCacheHitAndNegative(t *testing.T) {
	var calls int32
	c := newARPCache(30*time.Second, func() (map[string]string, error) {
		atomic.AddInt32(&calls, 1)
		return map[string]string{"192.0.2.135": "00-00-5E-00-53-2A"}, nil
	})
	now := time.Now()

	if mac, ok := c.lookup("192.0.2.135", now); !ok || mac != "00-00-5E-00-53-2A" {
		t.Fatalf("hit = (%q,%v)", mac, ok)
	}
	if _, ok := c.lookup("192.0.2.200", now.Add(time.Second)); ok {
		t.Fatal("absent IP reported as present")
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("table read %d times, want 1 (misses must be cached too)", n)
	}
}

func TestARPCacheTTLExpiry(t *testing.T) {
	var calls int32
	c := newARPCache(30*time.Second, func() (map[string]string, error) {
		atomic.AddInt32(&calls, 1)
		return map[string]string{}, nil
	})
	now := time.Now()
	c.lookup("192.0.2.135", now)
	c.lookup("192.0.2.135", now.Add(29*time.Second))
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("re-read within TTL: %d calls", n)
	}
	c.lookup("192.0.2.135", now.Add(31*time.Second))
	if n := atomic.LoadInt32(&calls); n != 2 {
		t.Fatalf("did not re-read after TTL: %d calls", n)
	}
}

func TestARPCacheFailsClosedOnReadError(t *testing.T) {
	var calls int32
	c := newARPCache(30*time.Second, func() (map[string]string, error) {
		atomic.AddInt32(&calls, 1)
		return nil, errors.New("table unavailable")
	})
	now := time.Now()
	if _, ok := c.lookup("192.0.2.135", now); ok {
		t.Fatal("lookup succeeded despite a table read error (must fail closed)")
	}
	if _, ok := c.lookup("192.0.2.135", now.Add(time.Second)); ok {
		t.Fatal("second lookup succeeded after a read error")
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("failures were re-read %d times; they must be cached for the TTL too", n)
	}
}

func TestARPCacheConcurrentLookupsReadOnce(t *testing.T) {
	var calls int32
	c := newARPCache(time.Second, func() (map[string]string, error) {
		atomic.AddInt32(&calls, 1)
		time.Sleep(10 * time.Millisecond) // widen the window a stampede would hit
		return map[string]string{"192.0.2.135": "00-00-5E-00-53-2A"}, nil
	})
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, ok := c.lookup("192.0.2.135", time.Now()); !ok {
				t.Error("concurrent lookup missed an entry that exists")
			}
		}()
	}
	wg.Wait()
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("50 concurrent lookups triggered %d table reads, want 1", n)
	}
}

func TestARPCacheNormalizesMAC(t *testing.T) {
	c := newARPCache(time.Second, func() (map[string]string, error) {
		return map[string]string{"192.0.2.135": "00:00:5e:00:53:2a"}, nil
	})
	mac, ok := c.lookup("192.0.2.135", time.Now())
	if !ok || mac != "00-00-5E-00-53-2A" {
		t.Fatalf("MAC not normalized on the way out: (%q,%v)", mac, ok)
	}
}
