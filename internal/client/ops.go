package client

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"remote/internal/proto"
)

// Run executes a command (sync or async) and returns the parsed response.
func (c *Client) Run(s Session, req proto.RunRequest, timeout time.Duration) (proto.RunResponse, error) {
	var out proto.RunResponse
	body, _ := json.Marshal(req)
	rb, _, err := c.doToken(s, "POST", "/run", body, timeout)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(rb, &out)
}

// LsOptions narrows a listing on the server, so a huge directory is not sent
// whole only to be filtered here.
type LsOptions struct {
	Glob string // filepath.Match pattern on the entry name; "" = all
	Max  int    // at most this many entries; 0 = all
}

func (c *Client) Ls(s Session, path string, opt LsOptions) (proto.LsResponse, error) {
	var out proto.LsResponse
	q := "/fs/ls?path=" + url.QueryEscape(path)
	if opt.Glob != "" {
		q += "&glob=" + url.QueryEscape(opt.Glob)
	}
	if opt.Max > 0 {
		q += "&max=" + strconv.Itoa(opt.Max)
	}
	rb, _, err := c.doToken(s, "GET", q, nil, 30*time.Second)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(rb, &out); err != nil {
		return out, err
	}
	// A remoted from before these options ignores them and sends everything, so
	// apply them here as well; against a current server this changes nothing.
	if opt.Glob != "" {
		kept := out.Entries[:0]
		for _, e := range out.Entries {
			if ok, _ := filepath.Match(opt.Glob, e.Name); ok {
				kept = append(kept, e)
			}
		}
		out.Entries = kept
	}
	out.Matched = max(out.Matched, len(out.Entries))
	if opt.Max > 0 && len(out.Entries) > opt.Max {
		out.Entries, out.Truncated = out.Entries[:opt.Max], true
	}
	return out, nil
}

func (c *Client) Cat(s Session, path string) (proto.CatResponse, error) {
	var out proto.CatResponse
	rb, _, err := c.doToken(s, "GET", "/fs/cat?path="+url.QueryEscape(path), nil, 60*time.Second)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(rb, &out)
}

// Lines fetches only the requested line slice of a remote text file, so callers
// never pull a whole file just to look at a few lines.
func (c *Client) Lines(s Session, req proto.LinesRequest) (proto.LinesResponse, error) {
	var out proto.LinesResponse
	body, _ := json.Marshal(req)
	rb, _, err := c.doToken(s, "POST", "/fs/lines", body, 60*time.Second)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(rb, &out)
}

func (c *Client) Grep(s Session, req proto.GrepRequest) (proto.GrepResponse, error) {
	var out proto.GrepResponse
	body, _ := json.Marshal(req)
	rb, _, err := c.doToken(s, "POST", "/fs/grep", body, 120*time.Second)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(rb, &out)
}

// Bytes fetches one byte range of a remote file without pulling the whole file
// (binary heads, offsets found earlier, or slices of very large files).
func (c *Client) Bytes(s Session, req proto.BytesRequest) (proto.BytesResponse, error) {
	var out proto.BytesResponse
	body, _ := json.Marshal(req)
	rb, _, err := c.doToken(s, "POST", "/fs/bytes", body, 60*time.Second)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(rb, &out)
}

func (c *Client) Edit(s Session, req proto.EditRequest) (proto.EditResponse, error) {
	var out proto.EditResponse
	body, _ := json.Marshal(req)
	rb, _, err := c.doToken(s, "POST", "/fs/edit", body, 30*time.Second)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(rb, &out)
}

// LineEdit applies a line-addressed edit (insert/delete/replace/append) on the
// server, which splices bytes instead of rewriting the file — so every line it
// does not touch keeps its exact terminator, and inserted lines adopt the one
// their neighbour already uses.
func (c *Client) LineEdit(s Session, req proto.LineEditRequest) (proto.LineEditResponse, error) {
	var out proto.LineEditResponse
	body, _ := json.Marshal(req)
	rb, _, err := c.doToken(s, "POST", "/fs/lineedit", body, 30*time.Second)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(rb, &out)
}

func (c *Client) Job(s Session, id string, outOff, errOff int64) (proto.JobResponse, error) {
	var out proto.JobResponse
	path := fmt.Sprintf("/jobs/%s?outOff=%d&errOff=%d", id, outOff, errOff)
	rb, _, err := c.doToken(s, "GET", path, nil, 30*time.Second)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(rb, &out)
}

func (c *Client) KillJob(s Session, id string) (proto.JobResponse, error) {
	var out proto.JobResponse
	rb, _, err := c.doToken(s, "DELETE", "/jobs/"+id, nil, 30*time.Second)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(rb, &out)
}

// Jobs lists the async jobs and sync runs executing on the server; all adds the
// finished async jobs it still keeps.
func (c *Client) Jobs(s Session, all bool) (proto.JobsResponse, error) {
	var out proto.JobsResponse
	path := "/joblist"
	if all {
		path += "?all=1"
	}
	req, err := c.signRequest(s, http.MethodGet, path, nil)
	if err != nil {
		return out, err
	}
	c.hc.Timeout = 30 * time.Second
	resp, err := c.hc.Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	rb, err := readBody(resp)
	if err != nil {
		return out, err
	}
	if resp.StatusCode == http.StatusNotFound && !isErrorReply(rb) {
		return out, fmt.Errorf("this remoted has no job list (it predates `remote jobs`); update the server")
	}
	if resp.StatusCode/100 != 2 {
		return out, statusError(resp, rb)
	}
	return out, json.Unmarshal(rb, &out)
}

// Shot captures a screenshot to a local PNG path.
func (c *Client) Shot(s Session, primary bool, localPath string) (int, error) {
	q := ""
	if primary {
		q = "?screen=primary"
	}
	rb, hdr, err := c.doToken(s, "GET", "/shot"+q, nil, 30*time.Second)
	if err != nil {
		return 0, err
	}
	if want := hdr.Get("X-Rmt-Sha256"); want != "" {
		got := sha256.Sum256(rb)
		if hex.EncodeToString(got[:]) != want {
			return 0, fmt.Errorf("integrity check failed on screenshot")
		}
	}
	if err := os.WriteFile(localPath, rb, 0o644); err != nil {
		return 0, err
	}
	return len(rb), nil
}

// ClipInfo reports clipboard contents metadata.
func (c *Client) ClipInfo(s Session) (map[string]any, error) {
	rb, _, err := c.doToken(s, "GET", "/clip", nil, 15*time.Second)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, json.Unmarshal(rb, &m)
}

// ClipImage saves a clipboard image to a local PNG path.
func (c *Client) ClipImage(s Session, localPath string) (int, error) {
	rb, _, err := c.doToken(s, "GET", "/clip/image", nil, 30*time.Second)
	if err != nil {
		return 0, err
	}
	if err := os.WriteFile(localPath, rb, 0o644); err != nil {
		return 0, err
	}
	return len(rb), nil
}

// Logout revokes the session server-side.
func (c *Client) Logout(s Session) error {
	_, _, err := c.doToken(s, "POST", "/logout", []byte("{}"), 10*time.Second)
	return err
}

// Whoami reports whether a session is still accepted by the server (used to
// decide if a cached session can be reused instead of minting a new one).
func (c *Client) Whoami(s Session) bool {
	_, _, err := c.doToken(s, "GET", "/whoami", nil, 5*time.Second)
	return err == nil
}

// readBody reads a response body to completion. The error from io.ReadAll used
// to be discarded, which meant a connection cut mid-body produced a short []byte
// that every caller treated as the whole result — a truncated download was
// written to disk and reported as success.
func readBody(resp *http.Response) ([]byte, error) {
	rb, err := io.ReadAll(resp.Body)
	if err != nil {
		return rb, fmt.Errorf("response body truncated after %d bytes: %w", len(rb), err)
	}
	return rb, nil
}
