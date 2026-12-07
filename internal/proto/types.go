package proto

// PingResponse is returned by GET /ping. The client checks Hostname against the
// value it expects, so an IP that silently moved to another machine (DHCP
// re-lease) is caught before any command is sent to a stranger.
type PingResponse struct {
	Hostname  string `json:"hostname"`
	Version   string `json:"version"`
	Pid       int    `json:"pid"`
	StartedAt string `json:"startedAt"`
	Proto     string `json:"proto"`
	Build     string `json:"build,omitempty"` // commit + build time of the daemon
}

// LoginRequest is the body of POST /login. A legacy client sends "{}" and signs
// with its shared key. A public-key client offers the public key it wants to be
// recognised by and signs with the matching Ed25519 private key; the server
// looks that key up among the enrolled clients and verifies the signature with
// it. Nothing here is secret — the public key is public by construction.
type LoginRequest struct {
	Pubkey string `json:"pubkey,omitempty"`
}

// LoginResponse is returned by POST /login. It carries only public material:
// for legacy sessions Salt feeds the shared-secret KDF (DeriveTokenSecret); a
// certificate session has no salt because there is no shared secret at all —
// the client keeps signing with its own private key.
type LoginResponse struct {
	TokenId   string `json:"tokenId"`
	Salt      string `json:"salt,omitempty"` // legacy sessions only
	IdleTtlMs int64  `json:"idleTtlMs"`
	AbsExpiry string `json:"absExpiry"` // RFC3339, absolute cap
	Hostname  string `json:"hostname"`
}

// RunRequest asks the server to execute one command via PowerShell.
type RunRequest struct {
	Cmd       string `json:"cmd"`
	Cwd       string `json:"cwd,omitempty"`
	TimeoutMs int64  `json:"timeoutMs,omitempty"` // 0 => server default
	Async     bool   `json:"async,omitempty"`     // true => return a jobId, don't wait
	Format    string `json:"format,omitempty"`    // "", "json" (append ConvertTo-Json)
}

// RunResponse is the synchronous result of POST /run.
type RunResponse struct {
	ExitCode   int    `json:"exitCode"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	DurationMs int64  `json:"durationMs"`
	Truncated  bool   `json:"truncated"`
	TimedOut   bool   `json:"timedOut"`
	Killed     bool   `json:"killed,omitempty"` // stopped by DELETE /jobs/{id} while it ran
	JobId      string `json:"jobId,omitempty"`  // set when Async was requested
}

// ErrorResponse is the body of any non-2xx. Auth failures deliberately use a
// single opaque message so probes learn nothing about which check tripped.
type ErrorResponse struct {
	Error string `json:"error"`
	Code  string `json:"code,omitempty"` // machine-readable, e.g. "token_expired"
}

// JobResponse is returned by GET /jobs/{id}. Out/Err carry the slice of each
// stream starting at the client-supplied offsets; OutNext/ErrNext are the
// offsets to send on the next poll. Status is running|done|killed.
type JobResponse struct {
	Id        string `json:"id"`
	Status    string `json:"status"`
	ExitCode  int    `json:"exitCode"`
	StartedAt string `json:"startedAt"`
	EndedAt   string `json:"endedAt,omitempty"`
	Out       string `json:"out"`
	Err       string `json:"err"`
	OutNext   int64  `json:"outNext"`
	ErrNext   int64  `json:"errNext"`
	OutSize   int64  `json:"outSize"`
	ErrSize   int64  `json:"errSize"`
	TimedOut  bool   `json:"timedOut,omitempty"`  // a sync run stopped by its timeout
	Truncated bool   `json:"truncated,omitempty"` // a sync run kept only the start of a stream
}

// Job status values.
const (
	JobRunning = "running"
	JobDone    = "done"
	JobKilled  = "killed"
)

// JobInfo is one entry of GET /joblist: an async job, or a synchronous run. A sync
// run is listed while it executes because its client may be gone (its own tool
// timed out, the connection dropped) while the command keeps running until the
// server-side timeout. Once it ends it is dropped if its response was delivered,
// and kept, Unread, if the client had gone, so the output can still be fetched.
type JobInfo struct {
	Id        string `json:"id"`
	Kind      string `json:"kind"`   // JobKindAsync | JobKindSync
	Status    string `json:"status"` // JobRunning | JobDone | JobKilled
	ExitCode  int    `json:"exitCode"`
	StartedAt string `json:"startedAt"`
	EndedAt   string `json:"endedAt,omitempty"`
	ElapsedMs int64  `json:"elapsedMs"`           // so far while running, total once ended
	TimeoutMs int64  `json:"timeoutMs,omitempty"` // 0: none (async) or unknown
	Cmd       string `json:"cmd"`                 // first non-blank line, shortened
	Cwd       string `json:"cwd,omitempty"`
	Client    string `json:"client,omitempty"` // enrolled name of the machine that started it
	Mine      bool   `json:"mine,omitempty"`   // started by the session asking
	Unread    bool   `json:"unread,omitempty"` // a sync run that ended after its client left, not yet read
}

// JobsResponse lists running jobs and sync runs plus unread sync results, newest
// first; with all=1 also the other finished jobs, the most recent JobsListCap of
// them, with Omitted counting the rest.
type JobsResponse struct {
	Jobs    []JobInfo `json:"jobs"`
	Omitted int       `json:"omitted,omitempty"`
}

// Job kinds for JobInfo.Kind.
const (
	JobKindAsync = "async"
	JobKindSync  = "sync"
)

// JobsListCap bounds how many finished jobs GET /jobs?all=1 returns.
const JobsListCap = 100

// FS types ----------------------------------------------------------------

// LsEntry is one directory entry from GET /fs/ls.
type LsEntry struct {
	Name    string `json:"name"`
	IsDir   bool   `json:"isDir"`
	Size    int64  `json:"size"`
	ModTime string `json:"modTime"`

	// Error is set when the entry was listed but its details could not be read
	// (it vanished mid-listing, or access was denied); Size and ModTime are then
	// empty. Such an entry is reported rather than left out, so a listing never
	// looks complete when it is not.
	Error string `json:"error,omitempty"`
}

// LsResponse lists a directory in name order. GET /fs/ls takes optional glob (a
// filepath.Match pattern on the name) and max (at most that many entries)
// query parameters; Matched counts every entry the glob admitted, and Truncated
// says max cut the listing short of that.
type LsResponse struct {
	Path      string    `json:"path"`
	Entries   []LsEntry `json:"entries"`
	Matched   int       `json:"matched,omitempty"`
	Truncated bool      `json:"truncated,omitempty"`
}

// CatResponse carries a text file already normalized to UTF-8 by the server.
type CatResponse struct {
	Path      string `json:"path"`
	Content   string `json:"content"`
	Truncated bool   `json:"truncated"`
	Encoding  string `json:"encoding"` // detected source encoding
}

// LinesRequest asks for a slice of a text file by line number (1-based, inclusive).
// Mode picks how the slice is chosen: head (first N), tail (last N) or range
// (From..To; To=0 means through end of file).
type LinesRequest struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
	N    int    `json:"n,omitempty"`    // head/tail: number of lines (0 => server default)
	From int    `json:"from,omitempty"` // range: first line
	To   int    `json:"to,omitempty"`   // range: last line, 0 => to end

	// NoTotal reads only around the requested lines instead of the whole file,
	// so a log of any size can be served; the price is that line numbers and
	// the total the read did not reach come back as LinesUnknown. UTF-8 only:
	// other encodings fall back to the whole-file path, or are refused when the
	// file is too large for it.
	NoTotal bool `json:"noTotal,omitempty"`
}

// LinesUnknown is reported for From, To or Total when a NoTotal request did not
// read far enough to know them (a tail that stopped before the start of the
// file, a head or range that stopped before its end).
const LinesUnknown = -1

// LinesResponse carries the selected lines (UTF-8, "\n"-joined, no trailing
// newline) and the file's total line count. From/To are 0 when nothing matched,
// and LinesUnknown where a NoTotal request left them unknown.
type LinesResponse struct {
	Path     string `json:"path"`
	Content  string `json:"content"`
	From     int    `json:"from"`
	To       int    `json:"to"`
	Total    int    `json:"totalLines"`
	Encoding string `json:"encoding"`
}

// Line-slice modes for LinesRequest.Mode.
const (
	LinesHead  = "head"
	LinesTail  = "tail"
	LinesRange = "range"
)

type GrepRequest struct {
	Pattern     string `json:"pattern"`
	Path        string `json:"path"`
	Recurse     bool   `json:"recurse"`
	IgnoreCase  bool   `json:"ignoreCase"`
	Glob        string `json:"glob,omitempty"` // filename filter, e.g. *.go
	MaxHits     int    `json:"maxHits,omitempty"`
	NoGBK       bool   `json:"noGbk,omitempty"`       // skip ANSI/GBK decoding (non-UTF-8 lines stay unreadable)
	MaxFileSize int64  `json:"maxFileSize,omitempty"` // skip files larger than this many bytes (0 => no limit)
}

// GrepHit is one matching line. Text is always valid UTF-8: either the original
// bytes (UTF-8 file), the decoded text (Encoding says from which charset), or
// empty with TextError set when the line matched but could not be decoded.
type GrepHit struct {
	File      string `json:"file"`
	Line      int    `json:"line"`
	Text      string `json:"text"`
	Encoding  string `json:"encoding,omitempty"`  // set when the line was decoded, e.g. "gbk"
	TextError string `json:"textError,omitempty"` // set when Text is not available, e.g. "decode-failed"
}

// GrepSkip reports a file that was not searched, and why.
type GrepSkip struct {
	File   string `json:"file"`
	Reason string `json:"reason"`
}

// Skip reasons.
const (
	GrepSkipBinary      = "binary"      // NUL bytes in the head: not text
	GrepSkipUndecodable = "undecodable" // not UTF-8 and not decodable ANSI/GBK text (e.g. UTF-16)
	GrepSkipTooLarge    = "too-large"   // bigger than the caller's maxFileSize
	GrepSkipUnreadable  = "unreadable"  // could not be listed or opened: the search is incomplete
)

// TextError values.
const (
	GrepTextDecodeFailed = "decode-failed" // the line matched but its bytes cannot be decoded
)

type GrepResponse struct {
	Hits         []GrepHit  `json:"hits"`
	Truncated    bool       `json:"truncated"`
	Skipped      []GrepSkip `json:"skipped,omitempty"`      // listed files that were not searched
	SkippedCount int        `json:"skippedCount,omitempty"` // total, even beyond the listed ones
}

// BytesRequest reads a byte range without loading the whole file. From is a
// 0-based offset; Len 0 means "to the end" (clipped to the server cap). Hex
// renders a hex dump instead of decoded text.
type BytesRequest struct {
	Path string `json:"path"`
	From int64  `json:"from"`
	Len  int64  `json:"len,omitempty"`
	Hex  bool   `json:"hex,omitempty"`
}

type BytesResponse struct {
	Path      string `json:"path"`
	From      int64  `json:"from"`
	Len       int64  `json:"len"`       // bytes actually returned
	TotalSize int64  `json:"totalSize"` // size of the file
	Truncated bool   `json:"truncated"` // the requested range was clipped
	Encoding  string `json:"encoding,omitempty"`
	Content   string `json:"content"`
}

// EditRequest performs an in-place exact replacement. Unless All is set the
// server requires exactly one match and refuses otherwise, reporting the count.
//
// The match is always BYTE-wise. GBK asks the server to encode Old/New into the
// machine's ANSI code page (GBK on a Chinese host) before matching, so a GBK
// file can be edited without decoding anything: only the encoded needle and its
// replacement are substituted, the rest of the file keeps its exact bytes.
type EditRequest struct {
	Path string `json:"path"`
	Old  string `json:"old"`
	New  string `json:"new"`
	All  bool   `json:"all"`
	GBK  bool   `json:"gbk,omitempty"`
}

type EditResponse struct {
	Replaced int `json:"replaced"`
}

// LineEditRequest performs a byte-level edit addressed by line number: insert
// at a line, delete a range, replace a range, or append at EOF.
//
// Line endings are never rewritten. Inserted text reuses the terminator the
// anchor line already carries (a CRLF line stays CRLF, an LF line stays LF) and
// bytes outside the affected range are copied verbatim — unlike a read-lines /
// write-lines round trip, which silently normalises the whole file to one style.
// Only when there is no anchor to copy (empty file, or appending to a file whose
// last line has no terminator) does the server fall back to the prevailing
// style.
type LineEditRequest struct {
	Path   string `json:"path"`
	Op     string `json:"op"`               // insert | delete | replace | append
	From   int    `json:"from,omitempty"`   // 1-based anchor line
	To     int    `json:"to,omitempty"`     // 1-based inclusive end; 0 means From
	Before bool   `json:"before,omitempty"` // insert before From instead of after it
	Text   string `json:"text,omitempty"`   // content for insert/replace/append
	GBK    bool   `json:"gbk,omitempty"`    // encode Text into the ANSI code page first
	Create bool   `json:"create,omitempty"` // append only: make the file if absent
}

// Line-edit operations for LineEditRequest.Op.
const (
	LineOpInsert  = "insert"
	LineOpDelete  = "delete"
	LineOpReplace = "replace"
	LineOpAppend  = "append"
)

type LineEditResponse struct {
	Path       string `json:"path"`
	Op         string `json:"op"`
	Added      int    `json:"added"`      // lines written in
	Removed    int    `json:"removed"`    // lines taken out
	TotalLines int    `json:"totalLines"` // line count after the edit
	EOL        string `json:"eol"`        // terminator used for new lines: crlf | lf
	Note       string `json:"note,omitempty"` // warning worth surfacing, e.g. a working tree whose line endings differ from the index
}

// Lock types --------------------------------------------------------------

// LockRequest asks to acquire (try-lock) an all-or-nothing set of paths.
type LockRequest struct {
	Paths  []string `json:"paths"`
	TtlMs  int64    `json:"ttlMs,omitempty"`  // 0 => server default
	Hard   bool     `json:"hard,omitempty"`   // also hold an OS deny-write handle (blocks other writers)
	Reason string   `json:"reason,omitempty"` // what the holder is doing, shown to whoever collides
}

// Grant is one acquired lock: a fencing token plus the baseline (crc32+size) of
// the file at lock time, so the later commit can detect out-of-band changes.
type Grant struct {
	Path      string `json:"path"`
	Token     string `json:"token"`
	ExpiresAt string `json:"expiresAt"`
	Crc32     uint32 `json:"crc32"`
	Size      int64  `json:"size"` // -1 if the file did not exist
}

type LockResponse struct {
	Grants []Grant `json:"grants"`
}

// RenewRequest/UnlockRequest carry the paths and their fencing tokens.
type RenewRequest struct {
	Paths  []string `json:"paths"`
	Tokens []string `json:"tokens"`
	TtlMs  int64    `json:"ttlMs,omitempty"`
}

type UnlockRequest struct {
	Paths  []string `json:"paths"`
	Tokens []string `json:"tokens"`
}

// LockInfo is one entry in GET /locks (owner is masked to a short prefix).
type LockInfo struct {
	Path       string `json:"path"`
	Owner      string `json:"owner"`
	ExpiresAt  string `json:"expiresAt"`
	Mine       bool   `json:"mine"`
	Hard       bool   `json:"hard"`             // true => an OS deny-write handle is held
	Client     string `json:"client,omitempty"` // registered client entry the holder logged in as
	SrcIP      string `json:"srcIP,omitempty"`  // where that session connects from
	Reason     string `json:"reason,omitempty"` // why it was taken, if the holder said
	AcquiredAt string `json:"acquiredAt,omitempty"`
}

type LocksResponse struct {
	Locks []LockInfo `json:"locks"`
}

// CommitResponse returns the new baseline after a verified write-back.
type CommitResponse struct {
	Crc32 uint32 `json:"crc32"`
	Size  int64  `json:"size"`
}

// Error codes the client keys off of.
const (
	CodeTokenExpired = "token_expired"
	CodeUnauthorized = "unauthorized"
	CodeBadRequest   = "bad_request"
	CodeTooLarge     = "too_large"
	CodeInternal     = "internal"
	CodeLockHeld     = "lock_held"     // another owner holds a requested path
	CodeNotOwner     = "not_owner"     // renew/unlock/commit without the lock
	CodeBaselineDiff = "baseline_diff" // file changed under you since lock time
	CodeIntegrity    = "integrity"     // uploaded crc/size mismatch
	// CodePubkeyRequired means the server accepts only public-key auth and
	// refused a shared-key login. It is reported verbatim, unlike every other
	// rejection (which stays opaque so probes learn nothing about which check
	// tripped), because the client can act on it: run `remote keygen` and have
	// the operator enroll the printed key.
	CodePubkeyRequired = "pubkey_required"
	// CodeMACRequired means policy demands a MAC-bound client and this entry has
	// none. Also actionable: the operator re-enrolls it with --mac.
	CodeMACRequired = "mac_required"
	// CodePaused means the operator paused the daemon: it is not an
	// authorization failure, so callers should come back later rather than
	// re-authenticate or give up.
	CodePaused = "paused"
)
