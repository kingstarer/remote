package server

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// A file can sit in the working tree as CRLF while git stores it as LF —
// typically checked out while core.autocrlf was on and the setting later turned
// off. Git reports such a file clean: the index's cached stat still matches it,
// so nothing ever compares the content. The moment any byte changes, git
// re-reads the file and reports *every* line as modified.
//
// That whole-file diff reads exactly like "the editor rewrote my line endings",
// and the usual reaction — normalising the file — buries a one-line change in a
// repo-wide reformat. The line edits here never rewrite a terminator (see
// spliceLines and TestEditPreservesBytes), so the diff is not theirs to answer
// for. Saying it out loud at edit time is the cheapest way to stop the
// misdiagnosis: 2026-09-20 it cost three rounds of "fix" on files that were
// never corrupted (a large internal repository alone has 91 files in this state).

// eolNoteMaxSize caps the file size worth asking git about. `ls-files --eol`
// classifies by reading the content, and the confusion this guards against
// happens on source files; a 32 MB log does not need a full extra read on every
// edit.
const eolNoteMaxSize = 4 << 20

// eolNote returns a one-line warning when path's working-tree line endings
// differ from what git has in the index, or "" when they agree, when git cannot
// say, or when the file is too big to be worth asking about.
func eolNote(path string) string {
	if fi, err := os.Stat(path); err != nil || fi.Size() > eolNoteMaxSize {
		return ""
	}
	return eolNoteFor(gitEOL(path))
}

// eolNoteFor is the wording, split out so it can be tested without a repo.
func eolNoteFor(index, worktree string, ok bool) string {
	if !ok || index == worktree {
		return ""
	}
	return "heads-up: git stores this file as " + index + " but the working tree is " +
		worktree + ", so git diff will show every line as changed. That predates this " +
		"edit — bytes outside the edited range were copied verbatim. Normalising the " +
		"file would bury the real change; leave it, or convert it in a commit of its own."
}

// gitEOL asks git for the index and working-tree line endings of one file.
// Anything unexpected — not a repo, no git on PATH, a path git does not track,
// a binary file — reports false so callers stay quiet instead of guessing.
func gitEOL(path string) (index, worktree string, ok bool) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// -C the file's own directory: the path may be anywhere, and git finds the
	// enclosing repo (or fails) on its own.
	cmd := exec.CommandContext(ctx, "git", "-C", filepath.Dir(abs),
		"ls-files", "--eol", "--", filepath.Base(abs))
	out, err := cmd.Output()
	if err != nil {
		return "", "", false
	}
	return parseLsFilesEOL(string(out))
}

// parseLsFilesEOL reads one `git ls-files --eol` record:
//
//	i/lf    w/crlf  attr/                 	UcServerApplication.java
//
// Only the two plain styles are worth reporting. "mixed", "none" and "-text"
// say nothing about whether a diff will explode, and empty output means git
// does not track the file at all.
func parseLsFilesEOL(out string) (index, worktree string, ok bool) {
	line := strings.TrimSpace(strings.SplitN(out, "\n", 2)[0])
	// Fields 0 and 1 are i/… and w/…; the path is last and is never inspected,
	// so a file whose name starts with "i/" cannot be mistaken for a style.
	fields := strings.Fields(line)
	if len(fields) < 3 {
		return "", "", false
	}
	index = strings.TrimPrefix(fields[0], "i/")
	worktree = strings.TrimPrefix(fields[1], "w/")
	if !strings.HasPrefix(fields[0], "i/") || !strings.HasPrefix(fields[1], "w/") {
		return "", "", false
	}
	if !plainEOL(index) || !plainEOL(worktree) {
		return "", "", false
	}
	return index, worktree, true
}

func plainEOL(style string) bool { return style == "lf" || style == "crlf" }
