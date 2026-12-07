package main

import (
	"errors"
	"strings"
	"testing"
)

// The bash wrapper switches Git Bash's argument rewriting off (see localPath), so
// remote maps its local paths itself; nothing else may change on the way.
func TestLocalPath(t *testing.T) {
	cygpath := func(p string) (string, error) {
		if p == "/tmp/x.bin" {
			return `C:\Users\me\AppData\Local\Temp\x.bin`, nil
		}
		return "", errors.New("no such mount")
	}
	for _, c := range []struct{ goos, msystem, in, want string }{
		{"windows", "MINGW64", "/c/Users/me/x.bin", "C:/Users/me/x.bin"},
		{"windows", "MINGW64", "/D/work", "D:/work"},
		{"windows", "MINGW64", "/d", "D:/"},
		{"windows", "MINGW64", "/tmp/x.bin", `C:\Users\me\AppData\Local\Temp\x.bin`},
		{"windows", "MINGW64", "C:/Users/me/x.bin", "C:/Users/me/x.bin"},
		{"windows", "MINGW64", `C:\Users\me\x.bin`, `C:\Users\me\x.bin`},
		{"windows", "MINGW64", "rel/x.bin", "rel/x.bin"},
		{"windows", "MINGW64", "//server/share/x", "//server/share/x"},
		// Outside Git Bash only the drive form is mapped: nobody means C:\c\Users
		// by /c/Users, while \tmp may well be a real folder on the current drive.
		{"windows", "", "/c/Users/me/x.bin", "C:/Users/me/x.bin"},
		{"windows", "", "/tmp/x.bin", "/tmp/x.bin"},
		{"linux", "", "/c/Users/me/x.bin", "/c/Users/me/x.bin"},
	} {
		got, err := localPathWith(c.in, c.goos, c.msystem, cygpath)
		if err != nil || got != c.want {
			t.Errorf("localPathWith(%q, %s, %q) = %q, %v; want %q", c.in, c.goos, c.msystem, got, err, c.want)
		}
	}
	if _, err := localPathWith("/nowhere/x", "windows", "MINGW64", cygpath); err == nil || !strings.Contains(err.Error(), "/nowhere/x") {
		t.Errorf("a Git Bash path that cannot be mapped must fail loudly, got %v", err)
	}
}

// Git Bash rewrites arguments that start with / on their way into a Windows
// program: `// x` loses a slash unless a later / makes it look like a UNC path,
// and `/api` becomes C:/Program Files/Git/api. An edit whose old and new text
// were rewritten differently still matched, reported success and left `///` in a
// Go file. The bash wrapper turns the rewriting off; the other shells never do it.
func TestBashWrapperPassesArgumentsVerbatim(t *testing.T) {
	sh, ps1, cm := wrapperScripts(`C:\bin\remote.exe`, "work", `D:\code`)
	if !strings.Contains(sh, "export MSYS_NO_PATHCONV=1\n") {
		t.Errorf("bash wrapper must switch off Git Bash argument conversion:\n%s", sh)
	}
	if strings.Contains(ps1, "MSYS") || strings.Contains(cm, "MSYS") {
		t.Errorf("only bash rewrites arguments; ps1/cmd need nothing:\n%s\n%s", ps1, cm)
	}
}
