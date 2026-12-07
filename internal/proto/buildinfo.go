package proto

import (
	"runtime/debug"
	"strings"
)

// BuildInfo identifies exactly which build a binary is. Without it "is this exe
// the one those docs describe?" can only be answered by hashing files by hand,
// which is what happened every time the client was replaced mid-session.
type BuildInfo struct {
	Version  string // tool version
	Proto    string // wire protocol version
	Revision string // git commit (short); empty when built outside a checkout
	Time     string // commit time, RFC3339; empty when unknown
	Dirty    bool   // working tree had uncommitted changes at build time
}

// ReadBuildInfo reads the VCS stamps the Go toolchain embeds on its own for
// main packages built inside a git checkout (go1.18+). Nothing to wire into
// build.ps1 — a plain `go build` already carries them; `go test` does not, so
// the VCS fields are simply empty there.
func ReadBuildInfo() BuildInfo {
	b := BuildInfo{Version: Version, Proto: ProtoVersion}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return b
	}
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			b.Revision = s.Value
			if len(b.Revision) > 7 {
				b.Revision = b.Revision[:7]
			}
		case "vcs.time":
			b.Time = s.Value
		case "vcs.modified":
			b.Dirty = s.Value == "true"
		}
	}
	return b
}

// String renders the build as one line, e.g.
//
//	0.1.0 (proto 1, c1cacf4 2026-09-14T06:12:03Z)
//	0.1.0 (proto 1, c1cacf4 2026-09-14T06:12:03Z, dirty)
//	0.1.0 (proto 1, no vcs stamp)
//
// The parts after the version are what actually distinguishes two builds that
// share a version number.
func (b BuildInfo) String() string {
	var parts []string
	parts = append(parts, "proto "+b.Proto)
	switch {
	case b.Revision == "":
		parts = append(parts, "no vcs stamp")
	case b.Time == "":
		parts = append(parts, b.Revision)
	default:
		parts = append(parts, b.Revision+" "+b.Time)
	}
	if b.Dirty {
		parts = append(parts, "dirty")
	}
	return b.Version + " (" + strings.Join(parts, ", ") + ")"
}

// VersionLine is what `<tool> version` prints.
func VersionLine(tool string) string { return tool + " " + ReadBuildInfo().String() }
