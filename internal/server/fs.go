package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"regexp/syntax"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"remote/internal/proto"
)

const (
	catCap         = 4 << 20   // inline cat limit
	linesCap       = 16 << 20  // /fs/lines reads and decodes the whole file, so cap it here
	linesDefaultN  = 10        // default line count for head/tail
	downloadChunk  = 256 << 10 // send size for /fs/download: one owned buffer instead of a fresh one per chunk
	grepMaxHits    = 1000
	grepChunkSize  = 256 << 10 // grep streaming read size: big enough for the SIMD prefilter, small enough for CPU cache
	grepMaxSkipped = 100       // cap on the skipped files listed in one response
)

func (s *Server) registerFS(mux *http.ServeMux) {
	mux.HandleFunc("/fs/ls", s.guard(s.fsLs))
	mux.HandleFunc("/fs/stat", s.guard(s.fsStat))
	mux.HandleFunc("/fs/cat", s.guard(s.fsCat))
	mux.HandleFunc("/fs/lines", s.guard(s.fsLines))
	mux.HandleFunc("/fs/grep", s.guard(s.fsGrep))
	mux.HandleFunc("/fs/bytes", s.guard(s.fsBytes))
	mux.HandleFunc("/fs/edit", s.guard(s.fsEdit))
	mux.HandleFunc("/fs/lineedit", s.guard(s.fsLineEdit))
	mux.HandleFunc("/fs/download", s.guard(s.fsDownload))
	mux.HandleFunc("/fs/upload", s.guard(s.fsUpload))
	mux.HandleFunc("/fs/upload-stream", s.fsUploadStream) // authenticates from headers before reading the body, so not guard
}

// guard wraps a handler with body reading + token auth. The handler receives the
// already-read body (needed both for signature verification and for parsing).
func (s *Server) guard(h func(http.ResponseWriter, *http.Request, []byte)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, ok := s.readBody(w, r)
		if !ok {
			return
		}
		if ae := s.authcheck(r, body); ae != nil {
			s.replyAuthErr(w, ae)
			return
		}
		h(w, r, body)
	}
}

func (s *Server) fsLs(w http.ResponseWriter, r *http.Request, _ []byte) {
	q := r.URL.Query()
	path := q.Get("path")
	if path == "" {
		path = "."
	}
	glob := q.Get("glob")
	if err := validateGlob(glob); err != nil {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, err.Error())
		return
	}
	max := 0
	if v := q.Get("max"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "max must be a non-negative integer")
			return
		}
		max = n
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, err.Error())
		return
	}
	resp := lsEntries(entries, glob, max)
	resp.Path = path
	s.audit.logf("ls src=%s path=%q n=%d matched=%d truncated=%v", clientIP(r), path, len(resp.Entries), resp.Matched, resp.Truncated)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) fsStat(w http.ResponseWriter, r *http.Request, _ []byte) {
	path := r.URL.Query().Get("path")
	fi, err := os.Stat(path)
	if err != nil {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, proto.LsEntry{
		Name:    fi.Name(),
		IsDir:   fi.IsDir(),
		Size:    fi.Size(),
		ModTime: fi.ModTime().Format(time.RFC3339),
	})
}

// errIsDir is reported for a directory. Windows already fails the open, so this
// only covers the Unix shape of the same mistake — without it a limit of 0 would
// report a directory as an empty readable file.
var errIsDir = errors.New("is a directory")

// readFilePrefix returns at most limit bytes from the head of path, plus whether
// the file was longer than that. The whole-file read it replaces pulled in every
// byte before cutting down to the cap, so cat on a large log allocated and read
// the entire file only to throw away everything past the first few megabytes.
// Sizing the buffer from Stat keeps the cost proportional to what is returned.
func readFilePrefix(path string, limit int64) ([]byte, bool, error) {
	if limit < 0 {
		limit = 0
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if fi.IsDir() {
		return nil, false, &os.PathError{Op: "read", Path: path, Err: errIsDir}
	}
	size := fi.Size()
	truncated := size > limit
	if size > limit {
		size = limit
	}
	buf := make([]byte, size)
	if size == 0 {
		return buf, truncated, nil
	}
	// A short read only happens if the file shrank underneath us; returning what
	// was read beats failing the request.
	n, err := io.ReadFull(f, buf)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, false, err
	}
	return buf[:n], truncated, nil
}

func (s *Server) fsCat(w http.ResponseWriter, r *http.Request, _ []byte) {
	path := r.URL.Query().Get("path")
	raw, truncated, err := readFilePrefix(path, catCap)
	if err != nil {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, err.Error())
		return
	}
	text, enc := decodeText(raw)
	s.audit.logf("cat src=%s path=%q bytes=%d enc=%s", clientIP(r), path, len(raw), enc)
	writeJSON(w, http.StatusOK, proto.CatResponse{
		Path: path, Content: text, Truncated: truncated, Encoding: enc,
	})
}

func (s *Server) fsLines(w http.ResponseWriter, r *http.Request, body []byte) {
	var req proto.LinesRequest
	if err := json.Unmarshal(body, &req); err != nil || req.Path == "" {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "invalid lines request")
		return
	}
	switch req.Mode {
	case proto.LinesHead, proto.LinesTail, proto.LinesRange:
	default:
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "mode must be head, tail or range")
		return
	}
	fi, err := os.Stat(req.Path)
	if err != nil {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, err.Error())
		return
	}
	if fi.IsDir() {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "not a file")
		return
	}
	if req.NoTotal {
		view, ok, err := linesNoTotalFile(req, fi.Size())
		switch {
		case errors.Is(err, errLinesWindowTooLarge):
			writeErr(w, http.StatusBadRequest, proto.CodeTooLarge,
				"the requested lines exceed "+strconv.Itoa(linesCap>>20)+"MB; ask for fewer")
			return
		case err != nil:
			writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, err.Error())
			return
		case ok:
			s.audit.logf("lines src=%s path=%q mode=%s from=%d to=%d nototal=1",
				clientIP(r), req.Path, req.Mode, view.From, view.To)
			writeJSON(w, http.StatusOK, view)
			return
		case fi.Size() > linesCap:
			writeErr(w, http.StatusBadRequest, proto.CodeBadRequest,
				"--no-total reads UTF-8 text only, and this file is not UTF-8 (UTF-16, ANSI/GBK or binary); at over "+strconv.Itoa(linesCap>>20)+"MB it is also too large to decode whole. Use `remote run \"Get-Content -LiteralPath <path> -Tail N\"` or pull it first")
			return
		}
		// Not UTF-8 but small enough: the whole-file path below decodes it.
	}
	// The whole file is read and decoded so non-UTF-8 sources (GBK on a Chinese
	// Windows host, UTF-16) resolve exactly as in cat; that is why it is capped.
	if fi.Size() > linesCap {
		writeErr(w, http.StatusBadRequest, proto.CodeTooLarge,
			"file exceeds "+strconv.Itoa(linesCap>>20)+"MB; for a UTF-8 log add --no-total, otherwise use `remote run \"Get-Content -LiteralPath <path> -Tail N\"` or pull it first")
		return
	}
	view, err := s.linesView(req.Path, req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, err.Error())
		return
	}
	s.audit.logf("lines src=%s path=%q mode=%s from=%d to=%d total=%d",
		clientIP(r), req.Path, req.Mode, view.From, view.To, view.Total)
	writeJSON(w, http.StatusOK, view)
}

// linesNoTotalFile opens path and resolves a NoTotal request from it; see
// linesNoTotal for what ok=false means.
func linesNoTotalFile(req proto.LinesRequest, size int64) (proto.LinesResponse, bool, error) {
	f, err := os.Open(req.Path)
	if err != nil {
		return proto.LinesResponse{}, false, err
	}
	defer f.Close()
	view, ok, err := linesNoTotal(f, size, req, linesCap)
	view.Path = req.Path
	return view, ok, err
}

// isPlainUTF8 reports whether the bytes are UTF-8 and carry no byte-order mark,
// which is the case decodeText handles in pure Go. Reusing exactly that test is
// what keeps the sliced path's encoding label identical to the whole-file one.
func isPlainUTF8(b []byte) bool {
	if bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}) ||
		bytes.HasPrefix(b, []byte{0xFF, 0xFE}) ||
		bytes.HasPrefix(b, []byte{0xFE, 0xFF}) {
		return false
	}
	return utf8.Valid(b)
}

// countLines returns the number of lines splitFileLines would produce for the
// same bytes: one per newline, plus a final line when the text does not end with
// one. An empty file has no lines.
func countLines(b []byte) int {
	if len(b) == 0 {
		return 0
	}
	n := bytes.Count(b, []byte{'\n'})
	if b[len(b)-1] != '\n' {
		n++
	}
	return n
}

// lineStartOffset returns the offset at which the 1-based line n begins.
func lineStartOffset(b []byte, n int) int {
	off := 0
	for line := 1; line < n; line++ {
		j := bytes.IndexByte(b[off:], '\n')
		if j < 0 {
			return len(b)
		}
		off += j + 1
	}
	return off
}

// lineEndOffset returns the offset just past the last byte of line n, leaving out
// the newline that terminates it.
func lineEndOffset(b []byte, n int) int {
	off := 0
	for line := 1; ; line++ {
		j := bytes.IndexByte(b[off:], '\n')
		if j < 0 {
			return len(b)
		}
		if line == n {
			return off + j
		}
		off += j + 1
	}
}

// windowText returns lines from..to (1-based, inclusive) joined again, matching
// what splitFileLines followed by strings.Join would have produced — decoded from
// the window's bytes only.
func windowText(raw []byte, from, to int) string {
	return joinLines(raw[lineStartOffset(raw, from):lineEndOffset(raw, to)])
}

// joinLines turns the bytes of consecutive lines, without the newline after the
// last one, into the response form: "\n"-joined, each line without its CR.
func joinLines(seg []byte) string {
	lines := strings.Split(string(seg), "\n")
	for i, ln := range lines {
		lines[i] = strings.TrimRight(ln, "\r")
	}
	return strings.Join(lines, "\n")
}

// linesView resolves a line-window request. A plain UTF-8 file can be addressed
// by byte offset, so only the requested window is turned into strings; every
// other encoding keeps the original whole-file path, which hands the bytes to
// PowerShell to decode by the host code page.
//
// Counting the lines still means reading every byte, because the response carries
// the file's total. What the sliced path avoids is materialising the whole file
// as one string and then as one more string per line, only to keep a handful of
// them: for a 16MB log that is tens of megabytes of garbage per request.
func (s *Server) linesView(path string, req proto.LinesRequest) (proto.LinesResponse, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return proto.LinesResponse{}, err
	}
	if !isPlainUTF8(raw) {
		text, enc := decodeText(raw)
		lines := splitFileLines(text)
		from, to := sliceLineRange(req, len(lines))
		content := ""
		if from > 0 {
			content = strings.Join(lines[from-1:to], "\n")
		}
		return proto.LinesResponse{Path: path, Content: content, From: from, To: to, Total: len(lines), Encoding: enc}, nil
	}
	total := countLines(raw)
	from, to := sliceLineRange(req, total)
	content := ""
	if from > 0 {
		content = windowText(raw, from, to)
	}
	return proto.LinesResponse{Path: path, Content: content, From: from, To: to, Total: total, Encoding: "utf-8"}, nil
}

// splitFileLines splits decoded text into lines, dropping the empty last element
// produced by a trailing newline and any "\r" left behind by CRLF sources.
func splitFileLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	for i, ln := range lines {
		lines[i] = strings.TrimRight(ln, "\r")
	}
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	return lines
}

// sliceLineRange resolves a request into an inclusive 1-based line window; it
// returns (0, 0) when nothing matches (empty file or a range past the end).
func sliceLineRange(req proto.LinesRequest, total int) (int, int) {
	if total == 0 {
		return 0, 0
	}
	switch req.Mode {
	case proto.LinesHead:
		n := req.N
		if n <= 0 {
			n = linesDefaultN
		}
		if n > total {
			n = total
		}
		return 1, n
	case proto.LinesTail:
		n := req.N
		if n <= 0 {
			n = linesDefaultN
		}
		if n > total {
			n = total
		}
		return total - n + 1, total
	case proto.LinesRange:
		from, to := req.From, req.To
		if from < 1 {
			from = 1
		}
		if to <= 0 || to > total {
			to = total
		}
		if from > to {
			return 0, 0
		}
		return from, to
	}
	return 0, 0
}

// decodeText normalizes bytes to a UTF-8 string. It handles BOM-marked UTF-8 and
// UTF-16; for BOM-less bytes that are already valid UTF-8 it uses them directly;
// anything else (typically a legacy ANSI/GBK file on a Chinese Windows host) goes
// through the machine's ANSI code page.
//
// It takes bytes, not a path, on purpose. The ANSI branch used to hand the path
// to PowerShell, which read the whole file again — so `cat`'s prefix limit bounded
// the response but not the work, and the reply came back with its trailing
// newlines trimmed, silently differing from the UTF-8 branch on the same file.
func decodeText(b []byte) (string, string) {
	switch {
	case bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}):
		return string(b[3:]), "utf-8-bom"
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}):
		return decodeUTF16(b[2:], false), "utf-16le"
	case bytes.HasPrefix(b, []byte{0xFE, 0xFF}):
		return decodeUTF16(b[2:], true), "utf-16be"
	case utf8.Valid(b):
		return string(b), "utf-8"
	default:
		if t, ok := decodeANSI(b); ok {
			return t, "ansi"
		}
		return strings.ToValidUTF8(string(b), "\ufffd"), "binary?"
	}
}

func decodeUTF16(b []byte, bigEndian bool) string {
	if len(b)%2 != 0 {
		b = b[:len(b)-1]
	}
	u := make([]uint16, len(b)/2)
	for i := 0; i < len(u); i++ {
		if bigEndian {
			u[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
		} else {
			u[i] = uint16(b[2*i+1])<<8 | uint16(b[2*i])
		}
	}
	return string(utf16.Decode(u))
}

// matchedLine is one hit inside a single file.
type matchedLine struct {
	No        int
	Text      string
	Encoding  string // set when Text was decoded from a non-UTF-8 line, e.g. "gbk"
	TextError string // set when the line matched but Text is unavailable
}

// lineMatcher decides whether one line matches and whether a whole file can be
// skipped outright. It picks the cheapest strategy that is still exact:
//   - literals: the pattern is a case-sensitive literal or an alternation of
//     plain literals ("A|B|C"), so bytes.Contains is equivalent to the regexp
//     and avoids the engine's per-line call overhead. This matters most for
//     alternations, which Go's regexp cannot prefilter at all;
//   - fold: the pattern is case-insensitive and made of ASCII literals, so an
//     ASCII case-folding scan decides; the regexp is consulted only for text
//     holding one of the two non-ASCII characters that fold into ASCII (see
//     grep_fold.go);
//   - prefix: used only to prefilter whole files (any match must contain the
//     literal prefix), which stays sound even when the rest is a real regexp;
//   - otherwise the compiled regexp is used exactly as before.
type lineMatcher struct {
	re        *regexp.Regexp
	literals  [][]byte     // non-nil => literal fast path, one entry per alternative
	fold      []foldNeedle // non-nil => ASCII case-folding path, one entry per alternative
	foldTwins bool         // a fold needle holds k or s, which the Kelvin sign / long s also match
	prefix    []byte       // non-nil => mayContain may reject a file
}

func newLineMatcher(pattern string, ignoreCase bool) (*lineMatcher, error) {
	flags := ""
	if ignoreCase {
		flags = "(?i)"
	}
	re, err := regexp.Compile(flags + pattern)
	if err != nil {
		return nil, err
	}
	m := &lineMatcher{re: re}
	// Only case-sensitive patterns may take the bytes.Contains path: with (?i)
	// the regexp folds Unicode case, which bytes.Contains cannot reproduce.
	// Case-insensitive ASCII literals take the folding path instead, and still
	// keep the literal prefix below: matchRaw relies on it for lines that cannot
	// be decoded, exactly as before the folding path existed.
	if !ignoreCase {
		if lits, ok := literalAlternatives(pattern); ok {
			m.literals = lits
			return m, nil
		}
	} else if needles, ok := asciiFoldAlternatives(pattern); ok {
		m.fold = needles
		m.foldTwins = foldTwinsMatter(needles)
	}
	prefix, _ := re.LiteralPrefix()
	if prefix != "" {
		m.prefix = []byte(prefix)
	}
	return m, nil
}

// literalAlternatives reports whether pattern is a case-sensitive literal (or
// an alternation of plain literals such as "A|B|C" or "失败|超时") and returns
// the literal set. Such a pattern matches exactly the lines containing any of
// the literals, which lets it share the bytes.Contains fast path.
//
// Everything else is rejected so the regexp path keeps its exact semantics:
// empty branches ("a|" matches every line), anchors ("^A|B"), non-literal
// branches (`\d+|ERROR`), character classes ("a|b|c" simplifies to one), and
// inline case folding ("(?i)error|warn" uppercases its literals but still
// matches lowercase text).
func literalAlternatives(pattern string) ([][]byte, bool) {
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return nil, false
	}
	parsed = parsed.Simplify()
	literalOf := func(sub *syntax.Regexp) ([]byte, bool) {
		if sub.Op != syntax.OpLiteral || len(sub.Rune) == 0 ||
			sub.Flags&syntax.FoldCase != 0 {
			return nil, false
		}
		return []byte(string(sub.Rune)), true
	}
	switch parsed.Op {
	case syntax.OpLiteral:
		lit, ok := literalOf(parsed)
		if !ok {
			return nil, false
		}
		return [][]byte{lit}, true
	case syntax.OpAlternate:
		if len(parsed.Sub) < 2 {
			return nil, false
		}
		out := make([][]byte, 0, len(parsed.Sub))
		for _, sub := range parsed.Sub {
			lit, ok := literalOf(sub)
			if !ok {
				return nil, false
			}
			out = append(out, lit)
		}
		return out, true
	}
	return nil, false
}

// mayContain reports whether data could contain a match. Returning false lets
// the caller skip the file without splitting it into lines at all — on a
// recursive search that is where most of the speedup comes from.
func (m *lineMatcher) mayContain(data []byte) bool {
	switch {
	case m.literals != nil:
		for _, lit := range m.literals {
			if bytes.Contains(data, lit) {
				return true
			}
		}
		return false
	case m.fold != nil:
		return foldContainsAny(data, m.fold) || m.foldTwins && hasFoldTwin(data)
	case m.prefix != nil:
		return bytes.Contains(data, m.prefix)
	}
	return true
}

func (m *lineMatcher) matchLine(line []byte) bool {
	switch {
	case m.literals != nil:
		for _, lit := range m.literals {
			if bytes.Contains(line, lit) {
				return true
			}
		}
		return false
	case m.fold != nil:
		if foldContainsAny(line, m.fold) {
			return true
		}
		return m.foldTwins && hasFoldTwin(line) && m.re.Match(line)
	}
	return m.re.Match(line)
}

// matchRaw is the best-effort match for a line whose bytes cannot be decoded: it
// only knows the literal forms of the pattern, so ASCII needles still work (they
// are byte-identical in ANSI) while non-ASCII ones conservatively do not match.
func (m *lineMatcher) matchRaw(line []byte) bool {
	switch {
	case m.literals != nil:
		for _, lit := range m.literals {
			if bytes.Contains(line, lit) {
				return true
			}
		}
		return false
	case m.prefix != nil:
		return bytes.Contains(line, m.prefix)
	}
	return false
}

// errNotText marks input that cannot be searched as text at all (a UTF-16 file);
// callers report it as skipped. Input that merely fails the UTF-8 check is not
// an error: it is decoded line by line instead.
var errNotText = errors.New("not searchable text")

// errBinary marks a file whose head contains NUL bytes. Callers report it as
// skipped rather than searching it.
var errBinary = errors.New("binary file")

// lineSink consumes byte chunks and yields the same matches as scanning the
// whole file at once: 1-based line numbers across chunk boundaries, trailing CR
// stripped. It allocates nothing per line and stops consuming once max hits are
// collected, which lets the caller stop reading the file early.
//
// Line semantics mirror strings.Split(text, "\n"): the final newline produces a
// trailing empty line, and a file without one ends with its last partial line.
type lineSink struct {
	m      *lineMatcher
	opts   grepOptions
	max    int
	lineNo int
	hits   []matchedLine
	carry  []byte // tail after the last newline, prepended to the next chunk
	work   []byte // scratch buffer: carry + chunk
}

// init prepares s for one stream. It fills a value the caller owns instead of
// returning a new sink, so the sink itself stays off the heap.
func (s *lineSink) init(m *lineMatcher, max, bufSize int, opts grepOptions) {
	if max <= 0 {
		max = grepMaxHits
	}
	if bufSize < 1 {
		bufSize = grepChunkSize
	}
	*s = lineSink{m: m, opts: opts, max: max}
	need := bufSize + bufSize/2 // one chunk plus room for carry
	if sc := opts.scratch; sc != nil {
		s.work = sizedBuffer(sc.work, need)[:0]
		s.carry = sc.carry[:0]
	} else {
		s.work = make([]byte, 0, need)
	}
}

// release hands the buffers back to the scratch they came from, unless they
// grew too large to keep.
func (s *lineSink) release() {
	if sc := s.opts.scratch; sc != nil {
		sc.work, sc.carry = keepable(s.work), keepable(s.carry)
	}
}

// feed consumes one chunk. It reports false once the hit cap is reached, at
// which point the caller should stop reading.
func (s *lineSink) feed(chunk []byte) bool {
	if len(s.hits) >= s.max {
		return false
	}
	s.work = append(s.work[:0], s.carry...)
	s.work = append(s.work, chunk...)
	cut := bytes.LastIndexByte(s.work, '\n')
	if cut < 0 {
		// No complete line in this chunk yet: keep buffering. A keyword split
		// across chunks still matches later because carry is prepended.
		s.carry = append(s.carry[:0], s.work...)
		return true
	}
	body := s.work[:cut+1]
	s.carry = append(s.carry[:0], s.work[cut+1:]...)
	s.scan(body)
	return len(s.hits) < s.max
}

// finish flushes the last line (the text after the final newline, possibly
// empty), mirroring the trailing element strings.Split produces.
func (s *lineSink) finish() {
	if len(s.hits) >= s.max {
		return
	}
	s.lineNo++
	s.matchOne(s.carry)
	s.carry = s.carry[:0]
}

// record appends a hit, honouring the cap.
func (s *lineSink) record(h matchedLine) {
	if len(s.hits) >= s.max {
		return
	}
	s.hits = append(s.hits, h)
}

// scan consumes complete lines (body ends with "\n").
//
// When the whole chunk is UTF-8 (the common case) lines are matched directly
// after a chunk-level prefilter. Otherwise every line is classified on its own,
// so GBK lines and files mixing UTF-8 and GBK are handled line by line instead
// of being written off as unreadable.
func (s *lineSink) scan(body []byte) {
	if len(body) == 0 {
		return
	}
	if utf8.Valid(body) {
		if !s.m.mayContain(body) {
			// Chunk prefilter: nothing here can match, but line numbers must
			// stay accurate for whatever comes next.
			s.lineNo += bytes.Count(body, []byte{'\n'})
			return
		}
		s.walkLines(body, true)
		return
	}
	s.walkLines(body, false)
}

// walkLines matches the complete lines of body. When wholeChunk is true every
// line was already validated as UTF-8, so no per-line checks are needed.
func (s *lineSink) walkLines(body []byte, wholeChunk bool) {
	for pos := 0; pos < len(body); {
		line, next := nextLine(body, pos)
		pos = next
		s.lineNo++
		if wholeChunk {
			line = bytes.TrimRight(line, "\r")
			if s.m.matchLine(line) {
				s.record(matchedLine{No: s.lineNo, Text: string(line)})
			}
		} else {
			s.matchOne(line)
		}
		if len(s.hits) >= s.max {
			return
		}
	}
}

// matchOne matches a single line whose encoding is not known yet: UTF-8 is used
// as-is, anything else is decoded from the machine ANSI code page. A line that
// cannot be decoded still reports a hit when its raw bytes contain the needle,
// flagged so the caller knows the text is unavailable — never dropped silently
// and never handed out as mojibake.
func (s *lineSink) matchOne(line []byte) {
	line = bytes.TrimRight(line, "\r")
	switch {
	case utf8.Valid(line):
		if s.m.matchLine(line) {
			s.record(matchedLine{No: s.lineNo, Text: string(line)})
		}
	case s.opts.noGBK:
		// Decoding disabled: the line cannot take part.
	default:
		if text, ok := decodeANSI(line); ok {
			if s.m.matchLine([]byte(text)) {
				s.record(matchedLine{No: s.lineNo, Text: text, Encoding: "gbk"})
			}
		} else if s.m.matchRaw(line) {
			s.record(matchedLine{No: s.lineNo, Text: "", TextError: proto.GrepTextDecodeFailed})
		}
	}
}

// nextLine returns the line starting at pos (without the newline) and the
// position of the next line.
func nextLine(body []byte, pos int) ([]byte, int) {
	if i := bytes.IndexByte(body[pos:], '\n'); i >= 0 {
		return body[pos : pos+i], pos + i + 1
	}
	return body[pos:], len(body)
}

// grepOptions carries the caller's policy for one grep run.
type grepOptions struct {
	noGBK   bool         // do not decode ANSI/GBK lines: they cannot take part
	bufSize int          // read buffer size; 0 => default chunk
	scratch *grepScratch // buffers reused across files by one worker; nil => allocate per call
}

// grepStream scans r chunk by chunk and returns the matches plus a truncation
// flag. Binary files (NUL in the head) and UTF-16 files are reported as
// errBinary / errNotText so the caller can list them as skipped. Chunked reading
// keeps memory flat regardless of file size, stops reading as soon as the hit
// cap is reached, and avoids the allocation spikes of whole-file reads.
func grepStream(r io.Reader, m *lineMatcher, max int) ([]matchedLine, bool, error) {
	return grepStreamOpts(r, m, max, grepOptions{})
}

func grepStreamOpts(r io.Reader, m *lineMatcher, max int, opts grepOptions) ([]matchedLine, bool, error) {
	bufSize := opts.bufSize
	if bufSize < 1 {
		bufSize = grepChunkSize
	}
	var sink lineSink
	sink.init(m, max, bufSize, opts)
	defer sink.release()
	var buf []byte
	if sc := opts.scratch; sc != nil {
		sc.read = sizedBuffer(sc.read, bufSize)
		buf = sc.read
	} else {
		buf = make([]byte, bufSize)
	}
	first := true
	for {
		n, err := r.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if first {
				first = false
				// A UTF-16 BOM means text we cannot search; NUL bytes in the
				// head mean binary. Both are reported as skipped rather than
				// searched. The BOM check must come first: UTF-16 text is full
				// of NULs.
				if hasUTF16BOM(chunk) {
					return nil, false, errNotText
				}
				if looksBinary(chunk) {
					return nil, false, errBinary
				}
			}
			if !sink.feed(chunk) {
				break // hit cap reached: stop reading
			}
		}
		if err != nil {
			break
		}
		if n == 0 {
			break // defensive: no progress
		}
	}
	sink.finish()
	return sink.hits, len(sink.hits) >= sink.max, nil
}

// dirEntrySize reads the size the directory listing already carries. On Windows
// the entry is backed by what the listing returned, so this costs no extra
// syscall — unlike the os.Stat the worker would otherwise issue per file. A
// failed lookup reports grepSizeUnknown and the worker stats for itself.
func dirEntrySize(d os.DirEntry) int64 {
	if fi, err := d.Info(); err == nil {
		return fi.Size()
	}
	return grepSizeUnknown
}

func (s *Server) fsGrep(w http.ResponseWriter, r *http.Request, body []byte) {
	var req proto.GrepRequest
	if err := json.Unmarshal(body, &req); err != nil || req.Pattern == "" || req.Path == "" {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "invalid grep request")
		return
	}
	m, err := newLineMatcher(req.Pattern, req.IgnoreCase)
	if err != nil {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "bad regexp: "+err.Error())
		return
	}
	max := req.MaxHits
	if max <= 0 || max > grepMaxHits {
		max = grepMaxHits
	}

	if err := validateGlob(req.Glob); err != nil {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, err.Error())
		return
	}

	// Phase 1 — collect. Walking and filtering is cheap and stays serial, which
	// also keeps the skipped list in a deterministic order. The size comes from
	// the directory entry the walk already holds, so the pool does not stat
	// every file a second time. Anything that cannot be read is recorded rather
	// than dropped, so "searched everything, no hits" and "could not search it
	// all" never look alike.
	var walkSkips []proto.GrepSkip
	targets, err := collectTargets(req.Path, req.Recurse, req.Glob, func(file, reason string) {
		if len(walkSkips) < 200 { // cap the list; the count still reflects them all
			walkSkips = append(walkSkips, proto.GrepSkip{File: file, Reason: reason})
		}
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, err.Error())
		return
	}

	// Phase 2 — search the collected files in parallel. Each outcome is written
	// into the slot belonging to its file, so phase 3 does not care how the
	// goroutines were scheduled.
	jobs := runGrepJobs(targets, m, max, grepFileOpts{noGBK: req.NoGBK, maxFileSize: req.MaxFileSize}, 0)

	// Phase 3 — merge in walk order, applying the cap on the way out. Files the
	// walk could not read are folded in with the deliberate skips, but keep
	// their own reason so the caller can tell a partial search from a thorough
	// one that found nothing.
	resp := mergeGrepJobs(jobs, max)
	if len(walkSkips) > 0 {
		resp.Skipped = append(walkSkips, resp.Skipped...)
		resp.SkippedCount += len(walkSkips)
	}
	s.audit.logf("grep src=%s path=%q pat=%q hits=%d unreadable=%d",
		clientIP(r), req.Path, req.Pattern, len(resp.Hits), incompleteSkips(resp.Skipped))
	writeJSON(w, http.StatusOK, resp)
}

// fsBytes returns one byte range of a file without loading the whole file:
// os.Open + Seek + a bounded read. Text ranges are decoded like cat; --hex
// returns a hex dump for binary inspection.
func (s *Server) fsBytes(w http.ResponseWriter, r *http.Request, body []byte) {
	var req proto.BytesRequest
	if err := json.Unmarshal(body, &req); err != nil || req.Path == "" {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "invalid bytes request")
		return
	}
	fi, err := os.Stat(req.Path)
	if err != nil {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, err.Error())
		return
	}
	if fi.IsDir() {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "not a file")
		return
	}
	start, n, truncated := clipRange(fi.Size(), req.From, req.Len, bytesMaxLen)
	f, err := os.Open(req.Path)
	if err != nil {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, err.Error())
		return
	}
	defer f.Close()
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		writeErr(w, http.StatusInternalServerError, proto.CodeInternal, err.Error())
		return
	}
	data := make([]byte, n)
	if n > 0 {
		if _, err := io.ReadFull(f, data); err != nil && err != io.ErrUnexpectedEOF {
			writeErr(w, http.StatusInternalServerError, proto.CodeInternal, err.Error())
			return
		}
	}
	resp := proto.BytesResponse{
		Path:      req.Path,
		From:      start,
		Len:       int64(len(data)),
		TotalSize: fi.Size(),
		Truncated: truncated,
	}
	resp.Content, resp.Encoding = bytesDisplay(data, start, req.Hex)
	s.audit.logf("bytes src=%s path=%q from=%d len=%d of=%d hex=%v",
		clientIP(r), req.Path, start, len(data), fi.Size(), req.Hex)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) fsEdit(w http.ResponseWriter, r *http.Request, body []byte) {
	var req proto.EditRequest
	if err := json.Unmarshal(body, &req); err != nil || req.Path == "" || req.Old == "" {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "invalid edit request")
		return
	}
	data, err := os.ReadFile(req.Path)
	if err != nil {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, err.Error())
		return
	}

	// Matching is always byte-wise. With gbk=true the needle and its replacement
	// are first encoded into the machine's ANSI code page — that is what makes a
	// GBK file editable without decoding it. Encoding is strict: text the code
	// page cannot represent is refused rather than written out as '?'.
	oldB, newB := []byte(req.Old), []byte(req.New)
	if req.GBK {
		var ok bool
		if oldB, ok = encodeANSI(req.Old); !ok {
			writeErr(w, http.StatusBadRequest, proto.CodeBadRequest,
				"gbk: <old> contains characters the ANSI code page cannot represent")
			return
		}
		if newB, ok = encodeANSI(req.New); !ok {
			writeErr(w, http.StatusBadRequest, proto.CodeBadRequest,
				"gbk: <new> contains characters the ANSI code page cannot represent")
			return
		}
	}
	count := bytes.Count(data, oldB)
	if count == 0 {
		msg := "no match"
		if !req.GBK && !utf8.Valid(data) {
			// The file clearly is not UTF-8 text; point at the option instead of
			// leaving the caller to guess why a needle that is plainly there
			// cannot be found.
			msg += " (file contains non-UTF-8 bytes; for a GBK/ANSI file pass gbk=true)"
		}
		writeErr(w, http.StatusConflict, proto.CodeBadRequest, msg)
		return
	}
	if !req.All && count > 1 {
		writeErr(w, http.StatusConflict, proto.CodeBadRequest,
			"old string is not unique ("+strconv.Itoa(count)+" matches); pass all=true to replace every occurrence")
		return
	}
	var out []byte
	if req.All {
		out = bytes.ReplaceAll(data, oldB, newB)
	} else {
		out = bytes.Replace(data, oldB, newB, 1)
		count = 1
	}
	if err := atomicWrite(req.Path, out); err != nil {
		writeErr(w, http.StatusInternalServerError, proto.CodeInternal, err.Error())
		return
	}
	s.audit.logf("edit src=%s path=%q replaced=%d gbk=%v", clientIP(r), req.Path, count, req.GBK)
	writeJSON(w, http.StatusOK, proto.EditResponse{Replaced: count})
}

// eolOf returns the trailing CRLF or LF of a line, or nil when it has neither.
func eolOf(line []byte) []byte {
	if n := len(line); n > 0 && line[n-1] == '\n' {
		if n > 1 && line[n-2] == '\r' {
			return []byte("\r\n")
		}
		return []byte("\n")
	}
	return nil
}

// buildLines re-terminates caller-supplied text with eol. Whatever newline the
// caller happened to transport the text with is normalised away first, so a CRLF
// file never gains a bare LF (nor the reverse) merely because of how the request
// was encoded. A trailing newline in text is implied, not doubled.
func buildLines(text, eol []byte) ([]byte, int) {
	t := bytes.ReplaceAll(text, []byte("\r\n"), []byte("\n"))
	t = bytes.TrimSuffix(t, []byte("\n"))
	parts := bytes.Split(t, []byte("\n"))
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
		out = append(out, eol...)
	}
	return out, len(parts)
}

// fsLineEdit applies a line-addressed edit while leaving every byte outside the
// affected range untouched — in particular it never rewrites the line endings of
// the rest of the file, which is exactly what a read-lines/write-lines round
// trip through a shell does.
func (s *Server) fsLineEdit(w http.ResponseWriter, r *http.Request, body []byte) {
	var req proto.LineEditRequest
	if err := json.Unmarshal(body, &req); err != nil || req.Path == "" {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "invalid line-edit request")
		return
	}
	if req.Op == proto.LineOpAppend {
		s.fsLineAppend(w, r, req)
		return
	}
	data, err := os.ReadFile(req.Path)
	if err != nil {
		// Only append may create a file; every other op needs lines to address.
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, err.Error())
		return
	}
	text, ok := lineEditText(w, req)
	if !ok {
		return
	}
	res, lerr := spliceLines(data, req, text)
	if lerr != nil {
		writeErr(w, lerr.status, proto.CodeBadRequest, lerr.msg)
		return
	}
	if err := atomicWrite(req.Path, res.out); err != nil {
		writeErr(w, http.StatusInternalServerError, proto.CodeInternal, err.Error())
		return
	}
	s.replyLineEdit(w, r, req, res)
}

// fsLineAppend is the append op, streamed so a large file is never held in
// memory (see appendLines).
func (s *Server) fsLineAppend(w http.ResponseWriter, r *http.Request, req proto.LineEditRequest) {
	src, err := os.Open(req.Path)
	if err != nil {
		// append --create is the only way to make a new remote file from text.
		if !(os.IsNotExist(err) && req.Create) {
			writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, err.Error())
			return
		}
		src = nil
	} else {
		defer src.Close()
	}
	text, ok := lineEditText(w, req)
	if !ok {
		return
	}
	res, lerr, err := appendLines(req.Path, src, text)
	switch {
	case lerr != nil:
		writeErr(w, lerr.status, proto.CodeBadRequest, lerr.msg)
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, proto.CodeInternal, err.Error())
		return
	}
	s.replyLineEdit(w, r, req, res)
}

// lineEditText returns the request text as the bytes the file will hold. When
// --gbk text cannot be represented in the ANSI code page it answers the request
// itself and reports false.
func lineEditText(w http.ResponseWriter, req proto.LineEditRequest) ([]byte, bool) {
	if !req.GBK {
		return []byte(req.Text), true
	}
	text, ok := encodeANSI(req.Text)
	if !ok {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest,
			"gbk: text contains characters the ANSI code page cannot represent")
	}
	return text, ok
}

func (s *Server) replyLineEdit(w http.ResponseWriter, r *http.Request, req proto.LineEditRequest, res lineEditResult) {
	style := ""
	switch string(res.eol) {
	case "\r\n":
		style = "crlf"
	case "\n":
		style = "lf"
	}
	s.audit.logf("lineedit src=%s path=%q op=%s from=%d to=%d added=%d removed=%d",
		clientIP(r), req.Path, req.Op, req.From, req.To, res.added, res.removed)
	writeJSON(w, http.StatusOK, proto.LineEditResponse{
		Path: req.Path, Op: req.Op, Added: res.added, Removed: res.removed,
		TotalLines: res.total, EOL: style, Note: eolNote(req.Path),
	})
}

// serveDownload streams path to w, hashing as it goes, and reports whether the
// response was completed. It writes its own error responses, so the handler only
// has to add the audit line.
//
// The digest is announced in a trailer rather than a header because it is only
// known after the last byte. Producing it up front meant reading the whole file
// once to hash and again to send, while the client waited for the first byte;
// hashing inline overlaps the checksum with the transfer instead.
func serveDownload(w http.ResponseWriter, path string) (int64, bool) {
	f, err := os.Open(path)
	if err != nil {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, err.Error())
		return 0, false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "not a file")
		return 0, false
	}
	h := sha256.New()
	w.Header().Set("Content-Type", "application/octet-stream")
	// Declaring the trailer is what makes net/http emit the value written after
	// the body. It rules out Content-Length, since trailers need chunked framing.
	w.Header().Set("Trailer", "X-Rmt-Sha256")
	w.WriteHeader(http.StatusOK)
	// Hand-rolled rather than io.Copy over a TeeReader. Copying a *os.File into a
	// ResponseWriter normally lets net/http take the zero-copy path, and wrapping
	// the file hides that; io.Copy then falls back to allocating a buffer per
	// chunk. One owned buffer keeps the allocation flat while hashing inline.
	buf := make([]byte, downloadChunk)
	var sent int64
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
			if _, werr := w.Write(buf[:n]); werr != nil {
				return sent, false
			}
			sent += int64(n)
		}
		if rerr != nil {
			if rerr == io.EOF {
				break
			}
			return sent, false
		}
	}
	w.Header().Set("X-Rmt-Sha256", hex.EncodeToString(h.Sum(nil)))
	return sent, true
}

func (s *Server) fsDownload(w http.ResponseWriter, r *http.Request, _ []byte) {
	path := r.URL.Query().Get("path")
	n, ok := serveDownload(w, path)
	if !ok {
		return
	}
	s.audit.logf("download src=%s path=%q bytes=%d", clientIP(r), path, n)
}

func (s *Server) fsUpload(w http.ResponseWriter, r *http.Request, body []byte) {
	path := r.URL.Query().Get("path")
	if path == "" {
		writeErr(w, http.StatusBadRequest, proto.CodeBadRequest, "missing path")
		return
	}
	if dir := filepath.Dir(path); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
	}
	if err := atomicWrite(path, body); err != nil {
		writeErr(w, http.StatusInternalServerError, proto.CodeInternal, err.Error())
		return
	}
	sum := sha256.Sum256(body)
	s.audit.logf("upload src=%s path=%q bytes=%d", clientIP(r), path, len(body))
	writeJSON(w, http.StatusOK, map[string]any{
		"path": path, "bytes": len(body), "sha256": hex.EncodeToString(sum[:]),
	})
}

// atomicWrite writes to a sibling temp file then renames over the target, so a
// reader never sees a half-written file.
func atomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".remote-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	// os.Rename replaces an existing target on Windows too (it goes through
	// MoveFileEx with MOVEFILE_REPLACE_EXISTING), so the target must NOT be
	// deleted first: doing that opens a window where the old file is already
	// gone and the new one is not in place yet — precisely what "atomic" is
	// supposed to rule out.
	if err := os.Rename(tmpName, path); err != nil {
		// A failed replace (a hard lock denies the rename) must not litter the
		// directory with .remote-tmp-* files next to the file it failed to write.
		os.Remove(tmpName)
		return err
	}
	return nil
}

// validateGlob checks the caller's pattern once, up front. filepath.Match only
// reports ErrBadPattern when it actually walks a name, and that error used to be
// discarded per file — so `--glob '['` matched nothing, searched nothing, and
// returned exit 0 with no output, indistinguishable from a thorough search that
// found nothing.
func validateGlob(glob string) error {
	if glob == "" {
		return nil
	}
	if _, err := filepath.Match(glob, "probe"); err != nil {
		return fmt.Errorf("invalid glob %q: %v", glob, err)
	}
	return nil
}

// incompleteSkips counts the entries that mean the search did not cover
// everything. Binary and too-large files were looked at and deliberately passed
// over; an unreadable one was not, and only that makes the result partial.
func incompleteSkips(skips []proto.GrepSkip) int {
	n := 0
	for _, s := range skips {
		if s.Reason == proto.GrepSkipUnreadable {
			n++
		}
	}
	return n
}

// collectTargets lists the files to search. Failing to read the root is a
// failed request — there is no partial answer to give. Failing on something
// underneath is reported through onSkip so the caller can say the search was
// incomplete instead of quietly returning fewer files.
func collectTargets(root string, recurse bool, glob string, onSkip func(file, reason string)) ([]grepTarget, error) {
	var targets []grepTarget
	add := func(file string, size int64) {
		if glob != "" {
			// The pattern was validated up front, so a match error here can
			// only mean a name this pattern cannot judge; treat it as no match.
			if ok, err := filepath.Match(glob, filepath.Base(file)); err != nil || !ok {
				return
			}
		}
		targets = append(targets, grepTarget{file: file, size: size})
	}

	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		add(root, info.Size())
		return targets, nil
	}
	if !recurse {
		entries, err := os.ReadDir(root)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			if fi, err := e.Info(); err != nil {
				onSkip(filepath.Join(root, e.Name()), proto.GrepSkipUnreadable)
			} else {
				add(filepath.Join(root, e.Name()), fi.Size())
			}
		}
		return targets, nil
	}
	walkErr := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			if p == root {
				return err // the root itself: no partial answer is possible
			}
			onSkip(p, proto.GrepSkipUnreadable)
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.IsDir() {
			add(p, dirEntrySize(d))
		}
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	return targets, nil
}
