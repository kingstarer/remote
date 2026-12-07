package server

import (
	"os"
	"path/filepath"
	"testing"

	"remote/internal/proto"
)

// Creating a remote file used to need a donor: copy something existing, then
// replline it into shape. `append --create` is the one verb allowed to make a
// file, because append is the only op that does not address existing lines.
func TestAppendCreateMakesAMissingFile(t *testing.T) {
	c, s := lineEditClient(t)
	p := filepath.Join(t.TempDir(), "draft.md")

	if _, err := c.LineEdit(s, proto.LineEditRequest{
		Path: p, Op: proto.LineOpAppend, Text: "first\nsecond", Create: true,
	}); err != nil {
		t.Fatalf("append --create: %v", err)
	}
	// LF, because prevailingEOL refuses to invent CRLF for a brand new file.
	if got := readBack(t, p); got != "first\nsecond\n" {
		t.Errorf("got %q", got)
	}
}

// --create must not change what append does to a file that already exists;
// in particular it must not truncate it.
func TestAppendCreateOnExistingFileStillAppends(t *testing.T) {
	c, s := lineEditClient(t)
	p := writeTempFile(t, "alpha\r\nbeta\r\n")

	if _, err := c.LineEdit(s, proto.LineEditRequest{
		Path: p, Op: proto.LineOpAppend, Text: "gamma", Create: true,
	}); err != nil {
		t.Fatalf("append --create: %v", err)
	}
	if got := readBack(t, p); got != "alpha\r\nbeta\r\ngamma\r\n" {
		t.Errorf("got %q", got)
	}
}

// Without --create a missing file is still an error: silently creating files on
// a typo'd path is how drafts end up scattered across a machine.
func TestAppendWithoutCreateStillFailsOnMissingFile(t *testing.T) {
	c, s := lineEditClient(t)
	p := filepath.Join(t.TempDir(), "nope.md")

	if _, err := c.LineEdit(s, proto.LineEditRequest{
		Path: p, Op: proto.LineOpAppend, Text: "x",
	}); err == nil {
		t.Fatal("expected an error for a missing file without --create")
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Errorf("file should not have been created: %v", err)
	}
}

// The other ops address lines that must already exist, so --create cannot
// rescue them — the server ignores the flag and reports the missing file.
func TestCreateIsRejectedForOpsThatNeedExistingLines(t *testing.T) {
	c, s := lineEditClient(t)
	for _, op := range []string{proto.LineOpInsert, proto.LineOpDelete, proto.LineOpReplace} {
		p := filepath.Join(t.TempDir(), "nope.md")
		if _, err := c.LineEdit(s, proto.LineEditRequest{
			Path: p, Op: op, From: 1, Text: "x", Create: true,
		}); err == nil {
			t.Errorf("%s with --create on a missing file should fail", op)
		}
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s should not have created the file", op)
		}
	}
}
