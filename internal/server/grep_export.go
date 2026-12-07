package server

import (
	"errors"
	"os"

	"remote/internal/proto"
)

// GrepFileSummary searches one file through exactly the same code path as
// /fs/grep and returns a compact summary. It exists so external tools
// (benchmarks against ripgrep, diagnostics) do not have to re-implement the
// matcher. skip is "" or one of the proto.GrepSkip* reasons.
func GrepFileSummary(path, pattern string, ignoreCase, noGBK bool, maxHits int) (hits int, truncated bool, skip string, err error) {
	m, err := newLineMatcher(pattern, ignoreCase)
	if err != nil {
		return 0, false, "", err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return 0, false, "", err
	}
	if fi.IsDir() {
		return 0, false, "", errors.New("not a file")
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, false, "", err
	}
	defer f.Close()
	bufSize := int(fi.Size())
	if bufSize < 1 {
		bufSize = 1
	}
	if bufSize > grepChunkSize {
		bufSize = grepChunkSize
	}
	lines, truncated, err := grepStreamOpts(f, m, maxHits, grepOptions{noGBK: noGBK, bufSize: bufSize})
	switch err {
	case nil:
	case errBinary:
		return 0, false, proto.GrepSkipBinary, nil
	case errNotText:
		return 0, false, proto.GrepSkipUndecodable, nil
	default:
		return 0, false, "", err
	}
	return len(lines), truncated, "", nil
}
