package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"remote/internal/proto"
)

// A 32 MB CRLF log: large enough that per-line bookkeeping and output growth
// show up next to the unavoidable read and rewrite of the file.
func benchLineEdit(b *testing.B, req proto.LineEditRequest) {
	var sb strings.Builder
	for i := 0; sb.Len() < 32<<20; i++ {
		sb.WriteString("2026-09-14 20:00:00 INFO device=19999 seq=")
		sb.WriteString(strconv.Itoa(i))
		sb.WriteString("\r\n")
	}
	original := []byte(sb.String())
	dir := b.TempDir()
	al, err := newAuditLog(dir)
	if err != nil {
		b.Fatal(err)
	}
	defer al.Close()
	s := &Server{audit: al}
	req.Path = filepath.Join(dir, "big.log")
	body, _ := json.Marshal(req)
	b.SetBytes(int64(len(original)))
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		if err := os.WriteFile(req.Path, original, 0o644); err != nil {
			b.Fatal(err)
		}
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/fs/lineedit", bytes.NewReader(body))
		b.StartTimer()
		s.fsLineEdit(rec, r, body)
		if rec.Code != http.StatusOK {
			b.Fatal(rec.Body.String())
		}
	}
}

func BenchmarkLineEditAppend(b *testing.B) {
	benchLineEdit(b, proto.LineEditRequest{Op: proto.LineOpAppend, Text: "appended line"})
}
func BenchmarkLineEditInsert(b *testing.B) {
	benchLineEdit(b, proto.LineEditRequest{Op: proto.LineOpInsert, From: 300000, Text: "inserted line"})
}
func BenchmarkLineEditDelete(b *testing.B) {
	benchLineEdit(b, proto.LineEditRequest{Op: proto.LineOpDelete, From: 300000, To: 300010})
}
func BenchmarkLineEditReplace(b *testing.B) {
	benchLineEdit(b, proto.LineEditRequest{Op: proto.LineOpReplace, From: 300000, To: 300001, Text: "replaced"})
}

// The splice itself, without the file I/O that dominates the handler benchmarks:
// the old split-and-append against spliceLines on the same 32 MB buffer.
func BenchmarkSplice(b *testing.B) {
	var sb strings.Builder
	for i := 0; sb.Len() < 32<<20; i++ {
		sb.WriteString("2026-09-14 20:00:00 INFO device=19999 seq=")
		sb.WriteString(strconv.Itoa(i))
		sb.WriteString("\r\n")
	}
	data := []byte(sb.String())
	for _, c := range []struct {
		name string
		req  proto.LineEditRequest
	}{
		{"insert", proto.LineEditRequest{Op: proto.LineOpInsert, From: 300000, Text: "inserted line"}},
		{"delete", proto.LineEditRequest{Op: proto.LineOpDelete, From: 300000, To: 300010}},
	} {
		for _, impl := range []struct {
			name string
			fn   func([]byte, proto.LineEditRequest, []byte) (lineEditResult, *lineEditError)
		}{{"old", refSpliceLines}, {"new", spliceLines}} {
			b.Run(c.name+"/"+impl.name, func(b *testing.B) {
				b.SetBytes(int64(len(data)))
				b.ReportAllocs()
				for b.Loop() {
					if _, err := impl.fn(data, c.req, []byte(c.req.Text)); err != nil {
						b.Fatal(err.msg)
					}
				}
			})
		}
	}
}
