package server

import (
	"io/fs"
	"path/filepath"
	"time"

	"remote/internal/proto"
)

// lsEntries turns a directory listing into the response: filtered by glob (""
// admits everything), cut at max entries (0 = no limit) while every match is
// still counted, in the listing's own order. A huge directory therefore costs
// the caller only the entries it asked for, plus a count of the rest.
//
// An entry whose details cannot be read is kept with its error. It used to be
// skipped, which made a listing with missing entries indistinguishable from a
// complete one.
func lsEntries(entries []fs.DirEntry, glob string, max int) proto.LsResponse {
	var resp proto.LsResponse
	want := len(entries)
	if max > 0 && max < want {
		want = max
	}
	resp.Entries = make([]proto.LsEntry, 0, want)
	for _, e := range entries {
		if glob != "" {
			if ok, _ := filepath.Match(glob, e.Name()); !ok {
				continue
			}
		}
		resp.Matched++
		if max > 0 && len(resp.Entries) >= max {
			resp.Truncated = true
			continue
		}
		entry := proto.LsEntry{Name: e.Name(), IsDir: e.IsDir()}
		if fi, err := e.Info(); err != nil {
			entry.Error = err.Error()
		} else {
			entry.Size, entry.ModTime = fi.Size(), fi.ModTime().Format(time.RFC3339)
		}
		resp.Entries = append(resp.Entries, entry)
	}
	return resp
}
