package server

import (
	"fmt"
	"net"
	"sync"
	"time"

	"remote/internal/proto"
)

// ARP lookup policy.
//
// The MAC binding is verified by reading the local ARP/neighbour table — never
// by SendARP, which blocks ~15ms even on a cache hit and ~3.2s for an
// off-subnet target (both measured). A table read is ~0.5ms for 200 entries,
// and one read serves every lookup in the window, so the check costs
// effectively nothing per request.
//
// Every result is cached for the TTL, including "no entry" and "read failed":
// a missing MAC must fail closed (strict mode refuses the login) and a broken
// table must not turn into a per-request stall.
const arpCacheTTL = 30 * time.Second

type arpEntry struct {
	mac string
	ok  bool
}

type arpCache struct {
	ttl  time.Duration
	read func() (map[string]string, error)

	mu      sync.RWMutex
	entries map[string]arpEntry
	loaded  time.Time
}

func newARPCache(ttl time.Duration, read func() (map[string]string, error)) *arpCache {
	return &arpCache{ttl: ttl, read: read, entries: map[string]arpEntry{}}
}

// newServerARPCache is the production instance: cached reads of the real table.
func newServerARPCache() *arpCache {
	return newARPCache(arpCacheTTL, readARPTables)
}

// lookup returns the MAC bound to ip at time now. ok=false means "no usable
// entry" — callers must treat that as a failed check under strict mode, never
// as "this client has no MAC binding".
func (c *arpCache) lookup(ip string, now time.Time) (string, bool) {
	c.mu.RLock()
	if now.Sub(c.loaded) < c.ttl {
		e := c.entries[ip]
		c.mu.RUnlock()
		return e.mac, e.ok
	}
	c.mu.RUnlock()

	c.mu.Lock()
	defer c.mu.Unlock()
	// Double-check under the write lock: a stampede of expired lookups must
	// collapse into a single table read, not one read per waiting request.
	if now.Sub(c.loaded) < c.ttl {
		e := c.entries[ip]
		return e.mac, e.ok
	}

	table, err := c.read()
	entries := make(map[string]arpEntry, len(table))
	if err == nil {
		for ip, raw := range table {
			if mac, ok := proto.NormalizeMAC(raw); ok {
				entries[ip] = arpEntry{mac: mac, ok: true}
			}
		}
	}
	// A failed read leaves the map empty and still advances `loaded`, so the
	// failure is negative-cached for the TTL instead of retried per request.
	c.entries = entries
	c.loaded = now
	e := c.entries[ip]
	return e.mac, e.ok
}

// parseIPNetTable decodes the MIB_IPNETTABLE buffer returned by GetIpNetTable:
// a 32-bit entry count followed by 24-byte MIB_IPNETROW records.
//
// Record layout (little-endian host):
//
//	 0..3   dwIndex
//	 4..7   dwPhysAddrLen
//	 8..15  bPhysAddr[8]
//	16..19  dwAddr       (IPv4, network byte order)
//	20..23  dwType
//
// Rows with a hardware address length other than 6 and rows flagged INVALID
// are skipped; a count larger than the buffer stops the loop instead of
// panicking (the table can change between the sizing call and the read).
func parseIPNetTable(buf []byte) map[string]string {
	out := map[string]string{}
	if len(buf) < 4 {
		return out
	}
	n := int(le32(buf[0:4]))
	const rowSize = 24
	for i := 0; i < n; i++ {
		off := 4 + i*rowSize
		if off+rowSize > len(buf) {
			break
		}
		if le32(buf[off+4:off+8]) != 6 {
			continue
		}
		if le32(buf[off+20:off+24]) == 2 { // MIB_IPNET_TYPE_INVALID
			continue
		}
		ip := net.IPv4(buf[off+16], buf[off+17], buf[off+18], buf[off+19]).String()
		raw := fmt.Sprintf("%02X-%02X-%02X-%02X-%02X-%02X",
			buf[off+8], buf[off+9], buf[off+10], buf[off+11], buf[off+12], buf[off+13])
		if mac, ok := proto.NormalizeMAC(raw); ok {
			out[ip] = mac
		}
	}
	return out
}

func le32(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}
