package server

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"remote/internal/client"
	"remote/internal/proto"
)

// mixedEOL is the case that matters: CRLF and LF coexist and the last line has
// no terminator at all. Any edit that rewrites the file wholesale flattens all
// three facts; a byte splice has to preserve every one of them.
const mixedEOL = "alpha\r\nbeta\ngamma\r\ndelta"

func lineEditClient(t *testing.T) (*client.Client, client.Session) {
	t.Helper()
	f := newDownloadFixture(t)
	ts := httptest.NewServer(f.srv.Handler())
	t.Cleanup(ts.Close)
	return loginForDownload(t, f, ts)
}

func writeTempFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "f.txt")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func readBack(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestLineEditPreservesEachLineTerminator(t *testing.T) {
	c, s := lineEditClient(t)
	cases := []struct {
		name string
		req  proto.LineEditRequest
		want string
	}{
		{
			name: "insert after a CRLF line keeps CRLF",
			req:  proto.LineEditRequest{Op: proto.LineOpInsert, From: 1, Text: "NEW"},
			want: "alpha\r\nNEW\r\nbeta\ngamma\r\ndelta",
		},
		{
			name: "the same insert after an LF line stays LF",
			req:  proto.LineEditRequest{Op: proto.LineOpInsert, From: 2, Text: "NEW"},
			want: "alpha\r\nbeta\nNEW\ngamma\r\ndelta",
		},
		{
			name: "insert before a line adopts that line terminator",
			req:  proto.LineEditRequest{Op: proto.LineOpInsert, From: 2, Before: true, Text: "NEW"},
			want: "alpha\r\nNEW\nbeta\ngamma\r\ndelta",
		},
		{
			name: "delete removes the line and its own terminator",
			req:  proto.LineEditRequest{Op: proto.LineOpDelete, From: 2},
			want: "alpha\r\ngamma\r\ndelta",
		},
		{
			name: "delete a range",
			req:  proto.LineEditRequest{Op: proto.LineOpDelete, From: 2, To: 3},
			want: "alpha\r\ndelta",
		},
		{
			name: "replace a range uses the first replaced line terminator",
			req:  proto.LineEditRequest{Op: proto.LineOpReplace, From: 2, To: 3, Text: "X\nY"},
			want: "alpha\r\nX\nY\ndelta",
		},
		{
			name: "append to a file with no trailing newline",
			req:  proto.LineEditRequest{Op: proto.LineOpAppend, Text: "END"},
			want: "alpha\r\nbeta\ngamma\r\ndelta\r\nEND\r\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := writeTempFile(t, mixedEOL)
			req := tc.req
			req.Path = p
			if _, err := c.LineEdit(s, req); err != nil {
				t.Fatalf("LineEdit: %v", err)
			}
			if got := readBack(t, p); got != tc.want {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

// The terminator is decided by the file, never by however the caller happened to
// encode the request: CRLF in the payload must not leak into an LF file.
func TestLineEditIgnoresTerminatorInRequestText(t *testing.T) {
	c, s := lineEditClient(t)
	p := writeTempFile(t, "one\ntwo\n")
	if _, err := c.LineEdit(s, proto.LineEditRequest{
		Path: p, Op: proto.LineOpInsert, From: 1, Text: "A\r\nB\r\n",
	}); err != nil {
		t.Fatalf("LineEdit: %v", err)
	}
	if got, want := readBack(t, p), "one\nA\nB\ntwo\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A rejected edit must leave the file exactly as it was.
func TestLineEditRejectsOutOfRangeAndLeavesFileIntact(t *testing.T) {
	c, s := lineEditClient(t)
	p := writeTempFile(t, "one\ntwo\n")
	for _, req := range []proto.LineEditRequest{
		{Op: proto.LineOpInsert, From: 9},
		{Op: proto.LineOpDelete, From: 0},
		{Op: proto.LineOpDelete, From: 1, To: 9},
		{Op: proto.LineOpReplace, From: 2, To: 1, Text: "x"},
	} {
		req.Path = p
		if _, err := c.LineEdit(s, req); err == nil {
			t.Errorf("op=%s from=%d to=%d: expected an error", req.Op, req.From, req.To)
		}
	}
	if got, want := readBack(t, p), "one\ntwo\n"; got != want {
		t.Errorf("file must be untouched after a rejected edit: got %q", got)
	}
}
