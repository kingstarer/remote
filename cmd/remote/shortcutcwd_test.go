package main

import (
	"strings"
	"testing"
)

// Rerunning shortcut to pick up a new wrapper template must not forget the base
// dir baked into the wrappers it replaces. 137 regenerated without --cwd and lost
// D:\code\myproject without a word, which does not fail at once: short paths start
// being refused, and run without --cwd lands in remoted's own directory.
func TestShortcutKeepsTheBakedBaseDir(t *testing.T) {
	const dir = `D:\it's\proj`
	sh, ps1, cm := wrapperScripts(`C:\bin\remote.exe`, "work", dir)
	for kind, body := range map[string]string{"ps1": ps1, "cmd": cm, "bash": sh} {
		if got, kept := shortcutCwd(false, "", body); got != dir || !kept {
			t.Errorf("read back from the %s wrapper: %q, kept=%v; want %q", kind, got, kept, dir)
		}
	}
	if got, kept := shortcutCwd(true, `E:\other`, ps1); got != `E:\other` || kept {
		t.Errorf("an explicit --cwd must win: %q, kept=%v", got, kept)
	}
	if got, kept := shortcutCwd(true, "", ps1); got != "" || kept {
		t.Errorf("--cwd= must drop the base dir: %q, kept=%v", got, kept)
	}
	_, bare, _ := wrapperScripts(`C:\bin\remote.exe`, "work", "")
	if got, kept := shortcutCwd(false, "", bare, ""); got != "" || kept {
		t.Errorf("nothing baked, nothing kept: %q, kept=%v", got, kept)
	}
}

// A quote in the base dir must not end the bash single-quoted word early.
func TestBashWrapperQuotesTheBaseDir(t *testing.T) {
	sh, _, _ := wrapperScripts(`C:\bin\remote.exe`, "work", `D:\it's\proj`)
	if !strings.Contains(sh, `export REMOTE_CWD='D:\it'\''s\proj'`+"\n") {
		t.Errorf("base dir not quoted for bash:\n%s", sh)
	}
}
