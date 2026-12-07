package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// localPath maps a Git Bash path given for a local file to a Windows one.
//
// Git Bash rewrites every argument that starts with / on its way into a Windows
// program, and the rewriting is only right for paths: `// x` loses a slash
// unless a later / makes it look like a UNC path, and `/api` becomes
// C:/Program Files/Git/api. Text passed to remote is rewritten the same way and
// still gets matched or written — an edit whose old and new text were rewritten
// differently reported success and left `///` in a Go file. So the bash wrapper
// sets MSYS_NO_PATHCONV and arguments arrive as typed, and the few that name a
// local file come through here: /c/Users/me becomes C:/Users/me, and any other
// Git Bash path (/tmp/x) is asked of cygpath.
//
// Without the mapping such a path would not fail: Windows reads /c/Users/me as a
// folder on the current drive, and a pull reported success after writing
// C:\c\Users\me. The drive form is therefore mapped even outside Git Bash —
// nobody means C:\c\... by it — while other leading-slash paths are left to
// Windows there. Elsewhere than Windows a leading / is an ordinary path.
func localPath(p string) (string, error) {
	return localPathWith(p, runtime.GOOS, os.Getenv("MSYSTEM"), cygpathW)
}

func localPathWith(p, goos, msystem string, cygpath func(string) (string, error)) (string, error) {
	if goos != "windows" || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return p, nil
	}
	if len(p) >= 2 && isASCIILetter(p[1]) && (len(p) == 2 || p[2] == '/') {
		return strings.ToUpper(p[1:2]) + ":/" + strings.TrimPrefix(p[2:], "/"), nil
	}
	if msystem == "" {
		return p, nil
	}
	w, err := cygpath(p)
	if err != nil {
		return "", fmt.Errorf("local path %q: cannot map this Git Bash path to a Windows one (%v); write it as C:/...", p, err)
	}
	return w, nil
}

func cygpathW(p string) (string, error) {
	out, err := exec.Command("cygpath", "-w", p).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(out), "\r\n"), nil
}

func isASCIILetter(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}
