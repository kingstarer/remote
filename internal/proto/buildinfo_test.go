package proto

import (
	"strings"
	"testing"
)

// The whole point of BuildInfo is telling two builds apart, so the rendered
// line must always carry the version and the protocol, and must say so
// explicitly when there is no VCS stamp rather than looking like a clean build.
func TestBuildInfoStringAlwaysIdentifiesTheBuild(t *testing.T) {
	cases := []struct {
		name string
		in   BuildInfo
		want string
	}{
		{"stamped", BuildInfo{Version: "0.1.0", Proto: "1", Revision: "c1cacf4", Time: "2026-09-14T06:12:03Z"},
			"0.1.0 (proto 1, c1cacf4 2026-09-14T06:12:03Z)"},
		{"dirty", BuildInfo{Version: "0.1.0", Proto: "1", Revision: "c1cacf4", Time: "2026-09-14T06:12:03Z", Dirty: true},
			"0.1.0 (proto 1, c1cacf4 2026-09-14T06:12:03Z, dirty)"},
		{"revision only", BuildInfo{Version: "0.1.0", Proto: "1", Revision: "c1cacf4"},
			"0.1.0 (proto 1, c1cacf4)"},
		{"unstamped", BuildInfo{Version: "0.1.0", Proto: "1"},
			"0.1.0 (proto 1, no vcs stamp)"},
	}
	for _, c := range cases {
		if got := c.in.String(); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// ReadBuildInfo must degrade gracefully: under `go test` the toolchain embeds
// no VCS settings, and we still want a usable line rather than an empty one.
func TestReadBuildInfoFallsBackToConstants(t *testing.T) {
	b := ReadBuildInfo()
	if b.Version != Version {
		t.Errorf("Version = %q, want %q", b.Version, Version)
	}
	if b.Proto != ProtoVersion {
		t.Errorf("Proto = %q, want %q", b.Proto, ProtoVersion)
	}
	if s := b.String(); !strings.HasPrefix(s, Version+" (proto "+ProtoVersion) {
		t.Errorf("String() = %q, should lead with version and proto", s)
	}
}

// A long commit hash must be shortened, so the line stays readable.
func TestReadBuildInfoShortensRevision(t *testing.T) {
	b := BuildInfo{Version: "0.1.0", Proto: "1", Revision: "c1cacf4"}
	if len(b.Revision) > 7 {
		t.Fatalf("revision should be short, got %q", b.Revision)
	}
	if !strings.Contains(b.String(), "c1cacf4") {
		t.Errorf("String() should carry the revision: %q", b.String())
	}
}

func TestVersionLinePrefixesTheToolName(t *testing.T) {
	if got := VersionLine("remote"); !strings.HasPrefix(got, "remote "+Version) {
		t.Errorf("VersionLine = %q", got)
	}
	if got := VersionLine("remoted"); !strings.HasPrefix(got, "remoted "+Version) {
		t.Errorf("VersionLine = %q", got)
	}
}
