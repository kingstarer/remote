package server

import "testing"

func TestIsAnyIPRule(t *testing.T) {
	for _, r := range []string{"", "any", "ANY", " any ", "0.0.0.0", "0.0.0.0/0", " 0.0.0.0 "} {
		if !isAnyIPRule(r) {
			t.Errorf("isAnyIPRule(%q) = false, want true", r)
		}
	}
	for _, r := range []string{"192.0.2.135", "192.0.2.0/24", "1.2.3.4", "0.0.0.1"} {
		if isAnyIPRule(r) {
			t.Errorf("isAnyIPRule(%q) = true, want false", r)
		}
	}
}

// A configured-IP entry must win over a wildcard so a per-machine key cannot be
// bypassed by the shared wildcard key; the wildcard only serves un-enrolled IPs.
func TestClientsMatchingPrefersSpecificOverWildcard(t *testing.T) {
	s := &Server{cfg: Config{Clients: []Client{
		{Name: "wild", IP: "0.0.0.0", Key: "wildkey"},
		{Name: "clientb", IP: "192.0.2.137", Key: "specifickey"},
		{Name: "clientb-off", IP: "192.0.2.137", Key: "x", Disabled: true},
	}}}
	has := func(cs []Client, name string) bool {
		for _, c := range cs {
			if c.Name == name {
				return true
			}
		}
		return false
	}
	// 137 has a specific entry -> only specific candidates; wildcard excluded.
	from137 := s.clientsMatching("192.0.2.137")
	if !has(from137, "clientb") {
		t.Errorf("specific clientb must match from its own IP: %+v", from137)
	}
	if has(from137, "wild") {
		t.Errorf("wildcard must NOT be a candidate when a specific entry matches: %+v", from137)
	}
	if has(from137, "clientb-off") {
		t.Errorf("disabled client must be excluded: %+v", from137)
	}
	// Un-enrolled IP -> wildcard is the only fallback.
	fromOther := s.clientsMatching("203.0.113.9")
	if len(fromOther) != 1 || !has(fromOther, "wild") {
		t.Errorf("un-enrolled IP should match only the wildcard: %+v", fromOther)
	}
}

func TestIPInDenyList(t *testing.T) {
	yes := [][2]string{
		{"192.0.2.137", "192.0.2.137"},
		{"10.0.0.0/8", "10.9.9.9"},
		{"0.0.0.0/0", "8.8.8.8"}, // explicit deny-all via CIDR is allowed
	}
	for _, c := range yes {
		if !ipInDenyList(c[0], c[1]) {
			t.Errorf("ipInDenyList(%q, %q) = false, want true", c[0], c[1])
		}
	}
	no := [][2]string{
		{"", "1.2.3.4"},        // blank never matches — must not lock everyone out
		{"  ", "1.2.3.4"},      //
		{"any", "1.2.3.4"},     // no wildcard shortcut on the denylist
		{"0.0.0.0", "1.2.3.4"}, // bare 0.0.0.0 is a literal here, not "all"
		{"192.0.2.137", "192.0.2.138"},
		{"10.0.0.0/8", "11.0.0.1"},
	}
	for _, c := range no {
		if ipInDenyList(c[0], c[1]) {
			t.Errorf("ipInDenyList(%q, %q) = true, want false", c[0], c[1])
		}
	}
}

// The denylist must win over every allow rule, including a 0.0.0.0 wildcard.
func TestDenyWinsOverWildcard(t *testing.T) {
	s := &Server{cfg: Config{
		Clients: []Client{{Name: "wild", IP: "0.0.0.0", Key: "k"}},
		DenyIPs: []string{"203.0.113.0/24", "8.8.8.8"},
	}}
	for _, ip := range []string{"203.0.113.9", "8.8.8.8"} {
		if !s.isDenied(ip) {
			t.Errorf("isDenied(%q) = false, want true", ip)
		}
		if s.isAllowedIP(ip) {
			t.Errorf("isAllowedIP(%q) = true, want false (denylist wins over wildcard)", ip)
		}
		if got := s.clientsMatching(ip); got != nil {
			t.Errorf("clientsMatching(%q) = %+v, want nil (denied)", ip, got)
		}
	}
	// A non-denied IP still passes via the wildcard.
	if !s.isAllowedIP("1.2.3.4") {
		t.Error("non-denied IP should be allowed by the wildcard")
	}
	if got := s.clientsMatching("1.2.3.4"); len(got) != 1 || got[0].Name != "wild" {
		t.Errorf("non-denied IP should match the wildcard, got %+v", got)
	}
}
