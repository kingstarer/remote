package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeWrapper(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readWrapper(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A template fix reaches nobody if it waits for someone to rerun `server
// shortcut`, and nothing tells them to. So wrappers that launch this executable
// are brought up to date on their own, keeping their base dir: 137 still had a
// bash wrapper that let Git Bash rewrite arguments, and no .ps1 at all.
func TestRefreshWrappersUpgradesStaleOnes(t *testing.T) {
	dir := t.TempDir()
	exe := `C:\Tools\remote\bin\remote.exe`
	sh, ps1, cm := wrapperScripts(exe, "work", `D:\code\myproject`)
	staleSh := strings.Replace(sh, "export MSYS_NO_PATHCONV=1\n", "", 1)
	writeWrapper(t, filepath.Join(dir, "remotework"), staleSh)
	writeWrapper(t, filepath.Join(dir, "remotework.cmd"), cm)

	// os.Executable may spell the path differently from the wrapper.
	self := `c:\tools\remote\bin\remote.exe`
	if !refreshWrappersIn(dir, self, "work") {
		t.Fatal("stale wrappers were not refreshed")
	}
	for name, want := range map[string]string{"remotework": sh, "remotework.ps1": ps1, "remotework.cmd": cm} {
		if got := readWrapper(t, filepath.Join(dir, name)); got != want {
			t.Errorf("%s after refresh:\n%s\nwant:\n%s", name, got, want)
		}
	}
	if refreshWrappersIn(dir, self, "work") {
		t.Error("up-to-date wrappers were rewritten")
	}
}

// Only what shortcut wrote for this name and this executable is ever touched.
func TestRefreshWrappersLeavesOtherFilesAlone(t *testing.T) {
	dir := t.TempDir()
	mine := `C:\bin\remote.exe`
	foreign := "#!/usr/bin/env bash\nexec C:/bin/remote.exe --server work \"$@\"\n"
	writeWrapper(t, filepath.Join(dir, "remotework"), foreign)
	if refreshWrappersIn(dir, mine, "work") || readWrapper(t, filepath.Join(dir, "remotework")) != foreign {
		t.Error("a hand-written remotework was rewritten")
	}

	other := t.TempDir()
	sh, _, _ := wrapperScripts(`D:\elsewhere\remote.exe`, "work", "")
	stale := strings.Replace(sh, "export MSYS_NO_PATHCONV=1\n", "", 1)
	writeWrapper(t, filepath.Join(other, "remotework"), stale)
	if refreshWrappersIn(other, mine, "work") || readWrapper(t, filepath.Join(other, "remotework")) != stale {
		t.Error("wrappers for another copy of remote were rewritten")
	}
}

// Called without the wrapper and with Git Bash's conversion on, remote can still
// see the damage in two shapes: `// x` arrives as `/ x` (a single leading slash
// survives conversion no other way), and `/word` arrives under the Git Bash root.
func TestGitBashRewrote(t *testing.T) {
	root := func() string { return "C:/Program Files/Git/" }
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"edit", `D:\x.go`, "/ old", "// new"}, "/ old"},
		{[]string{"grep", "C:/Program Files/Git/api/v1", "."}, "C:/Program Files/Git/api/v1"},
		{[]string{"pull", `D:\x`, "C:/Users/me/x"}, ""},
		{[]string{"edit", `D:\x.go`, "// a/b", "x"}, ""},
		{[]string{"run", "Get-ChildItem"}, ""},
	} {
		got, _ := gitBashRewrote(c.args, root)
		if got != c.want {
			t.Errorf("gitBashRewrote(%q) = %q, want %q", c.args, got, c.want)
		}
	}
}
