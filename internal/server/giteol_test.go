package server

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseLsFilesEOL(t *testing.T) {
	cases := []struct {
		name             string
		out              string
		index, worktree  string
		ok               bool
	}{
		{"mismatch", "i/lf\tw/crlf\tattr/                 \tUcServerApplication.java\n", "lf", "crlf", true},
		{"agree", "i/lf\tw/lf\tattr/                 \tmain.go\n", "lf", "lf", true},
		{"crlf both", "i/crlf  w/crlf  attr/                 \tsetup.bat\n", "crlf", "crlf", true},
		// Untracked file: git prints nothing and we must not invent an answer.
		{"untracked", "", "", "", false},
		// Binary and unclassifiable files say nothing about diff behaviour.
		{"binary", "i/-text w/-text attr/                 \tlogo.png\n", "", "", false},
		{"mixed", "i/mixed w/mixed attr/                 \tmessy.txt\n", "", "", false},
		{"none", "i/none  w/none  attr/                 \tempty.txt\n", "", "", false},
		// A truncated or unexpected record must not be read as a style.
		{"short", "i/lf\n", "", "", false},
		{"not eol output", "some unrelated output\n", "", "", false},
		// Only the first record matters: the caller asks about one file.
		{"first record wins", "i/lf\tw/crlf\tattr/\ta.txt\ni/lf\tw/lf\tattr/\tb.txt\n", "lf", "crlf", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			index, worktree, ok := parseLsFilesEOL(c.out)
			if ok != c.ok || index != c.index || worktree != c.worktree {
				t.Errorf("parseLsFilesEOL(%q) = %q, %q, %v; want %q, %q, %v",
					c.out, index, worktree, ok, c.index, c.worktree, c.ok)
			}
		})
	}
}

func TestEOLNoteForOnlySpeaksOnMismatch(t *testing.T) {
	if note := eolNoteFor("lf", "crlf", true); note == "" {
		t.Fatal("a real mismatch must produce a note")
	} else if !strings.Contains(note, "predates this") {
		// The whole point is telling the reader the diff is not the edit's
		// doing; without that the note would just add to the confusion.
		t.Errorf("note must say the mismatch predates the edit, got %q", note)
	}
	for _, c := range []struct {
		name            string
		index, worktree string
		ok              bool
	}{
		{"same style", "lf", "lf", true},
		{"same style crlf", "crlf", "crlf", true},
		{"git could not say", "", "", false},
		// ok=false wins even when the styles differ: an unparsed record is not
		// evidence of anything.
		{"unparsed but different", "lf", "crlf", false},
	} {
		if note := eolNoteFor(c.index, c.worktree, c.ok); note != "" {
			t.Errorf("%s: want silence, got %q", c.name, note)
		}
	}
}

// TestEOLNoteAgainstRealGit drives the whole path through a real repository:
// commit an LF file, then put CRLF bytes in the working tree — the state that
// produced the 2026-09-20 misdiagnosis — and check we report it. Skipped where
// git is absent so the suite still runs.
func TestEOLNoteAgainstRealGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
	}
	git("init", "-q")
	// autocrlf=false is what the affected repos have; with it on, git would
	// convert on checkout and the mismatch could not survive.
	git("config", "core.autocrlf", "false")
	git("config", "user.email", "test@example.com")
	git("config", "user.name", "test")

	path := filepath.Join(dir, "sample.txt")
	if err := os.WriteFile(path, []byte("alpha\nbeta\ngamma\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "sample.txt")
	git("commit", "-q", "-m", "lf")

	if note := eolNote(path); note != "" {
		t.Fatalf("index and working tree agree, want silence, got %q", note)
	}

	if err := os.WriteFile(path, []byte("alpha\r\nbeta\r\ngamma\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	note := eolNote(path)
	if note == "" {
		t.Fatal("working tree turned CRLF while the index holds LF, want a note")
	}
	if !strings.Contains(note, "lf") || !strings.Contains(note, "crlf") {
		t.Errorf("note should name both styles, got %q", note)
	}

	// An untracked file in the same repo must stay quiet: git has no index
	// entry to compare against, and guessing would cry wolf on every scratch
	// file people edit.
	other := filepath.Join(dir, "scratch.txt")
	if err := os.WriteFile(other, []byte("x\r\ny\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if note := eolNote(other); note != "" {
		t.Errorf("untracked file, want silence, got %q", note)
	}
}

// TestEOLNoteSkipsBigFiles guards the size cap: classifying costs a full read,
// and it is not worth paying on every edit of a large file.
func TestEOLNoteSkipsBigFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "big.txt")
	if err := os.WriteFile(path, make([]byte, eolNoteMaxSize+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if note := eolNote(path); note != "" {
		t.Errorf("want silence above the size cap, got %q", note)
	}
}

// TestEOLNoteMissingFile: the edit handlers call this after writing, but a file
// that vanished underneath must not turn into an error or a stray note.
func TestEOLNoteMissingFile(t *testing.T) {
	if note := eolNote(filepath.Join(t.TempDir(), "gone.txt")); note != "" {
		t.Errorf("want silence for a missing file, got %q", note)
	}
}
