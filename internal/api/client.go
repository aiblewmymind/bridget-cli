// Package api is the client for mcp's /api/context/sync/v1 wire contract.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/version"
)

// Error is a contract error: HTTP status plus the body's error code and extras.
type Error struct {
	Status     int
	Code       string
	Message    string
	RetryAfter time.Duration
	Extra      map[string]any
	network    bool
}

func (e *Error) Error() string {
	if e.network {
		return "couldn't reach the server: " + e.Message
	}
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("server answered %d %s", e.Status, e.Code)
}

func asErr(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// IsSignedOut: 401 signed_out only (exit 4).
func IsSignedOut(err error) bool {
	e, ok := asErr(err)
	return ok && e.Status == 401 && e.Code == "signed_out"
}

func IsProRequired(err error) bool {
	e, ok := asErr(err)
	return ok && e.Status == 403 && e.Code == "pro_required"
}

func IsDisabled(err error) bool {
	e, ok := asErr(err)
	return ok && e.Status == 403 && e.Code == "disabled"
}

func IsBusy(err error) bool {
	e, ok := asErr(err)
	return ok && e.Status == 409 && e.Code == "busy"
}

func IsTooLarge(err error) bool {
	e, ok := asErr(err)
	return ok && e.Status == 413
}

func IsRateLimited(err error) bool {
	e, ok := asErr(err)
	return ok && e.Status == 429
}

func IsKindClash(err error) bool {
	e, ok := asErr(err)
	return ok && e.Status == 409 && e.Code == "kind_clash"
}

func intExtra(m map[string]any, k string) int {
	switch v := m[k].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

// IsMassDelete: 409 mass_delete with its count and limit.
func IsMassDelete(err error) (count, limit int, ok bool) {
	e, isE := asErr(err)
	if !isE || e.Status != 409 || e.Code != "mass_delete" {
		return 0, 0, false
	}
	return intExtra(e.Extra, "count"), intExtra(e.Extra, "limit"), true
}

// IsUpdateRequired: 426 update_required with the minimum version.
func IsUpdateRequired(err error) (string, bool) {
	e, ok := asErr(err)
	if !ok || e.Status != 426 {
		return "", false
	}
	min, _ := e.Extra["min_client_version"].(string)
	return min, true
}

func IsMayHaveSaved(err error) bool {
	e, ok := asErr(err)
	return ok && e.Status == 503 && e.Code == "may_have_saved"
}

// IsRetry: 503 retry — the server wrote nothing; behaves like unavailable for exit codes.
func IsRetry(err error) bool {
	e, ok := asErr(err)
	return ok && e.Status == 503 && e.Code == "retry"
}

// IsUnavailable: 503 unavailable or retry, network errors, timeouts, 5xx without a known code.
func IsUnavailable(err error) bool {
	e, ok := asErr(err)
	if !ok {
		return false
	}
	if e.network {
		return true
	}
	if e.Status == 503 && (e.Code == "unavailable" || e.Code == "retry") {
		return true
	}
	return e.Status >= 500 && e.Code != "may_have_saved"
}

// IsClaimHeld: 409 claim_held with its holder.
func IsClaimHeld(err error) (holder string, lastSeen time.Time, stale, ok bool) {
	e, isE := asErr(err)
	if !isE || e.Status != 409 || e.Code != "claim_held" {
		return "", time.Time{}, false, false
	}
	holder, _ = e.Extra["holder"].(string)
	if s, _ := e.Extra["last_seen_at"].(string); s != "" {
		lastSeen, _ = time.Parse(time.RFC3339, s)
	}
	stale, _ = e.Extra["stale"].(bool)
	return holder, lastSeen, stale, true
}

// IsNotFound: 404 not_found with what = sync | upload | path.
func IsNotFound(err error, what string) bool {
	e, ok := asErr(err)
	if !ok || e.Status != 404 || e.Code != "not_found" {
		return false
	}
	w, _ := e.Extra["what"].(string)
	return w == what
}

// Client talks to one server with one machine token.
type Client struct {
	server string
	token  string
	label  string
	httpc  *http.Client
	// Sleep is replaceable in tests.
	Sleep func(ctx context.Context, d time.Duration) error
}

// New builds a client. server is the mcp origin, e.g. https://example.com.
func New(server, token, label string, httpc *http.Client) *Client {
	if httpc == nil {
		httpc = &http.Client{Timeout: 60 * time.Second}
	}
	if label == "" {
		label = "Folder"
	}
	return &Client{server: strings.TrimRight(server, "/"), token: token, label: label, httpc: httpc, Sleep: sleepCtx}
}

// Server is the base URL.
func (c *Client) Server() string { return c.server }

// HTTP is the underlying client (used for storage URLs).
func (c *Client) HTTP() *http.Client { return c.httpc }

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	var payload []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = b
	}
	rateRetries, unavailRetries := 0, 0
	for {
		err := c.once(ctx, method, path, payload, out)
		if err == nil {
			return nil
		}
		e, ok := asErr(err)
		if !ok {
			return err
		}
		switch {
		case e.Status == 429 && rateRetries < 2:
			d := e.RetryAfter
			if d <= 0 {
				d = time.Second
			}
			if d > 30*time.Second {
				d = 30 * time.Second
			}
			if dl, has := ctx.Deadline(); has && time.Now().Add(d).After(dl) {
				return err
			}
			rateRetries++
			if serr := c.Sleep(ctx, d); serr != nil {
				return err
			}
		case method == http.MethodGet && e.Status == 503 && e.Code == "unavailable" && unavailRetries < 1:
			d := e.RetryAfter
			if d <= 0 {
				d = 5 * time.Second
			}
			if dl, has := ctx.Deadline(); has && time.Now().Add(d).After(dl) {
				return err
			}
			unavailRetries++
			if serr := c.Sleep(ctx, d); serr != nil {
				return err
			}
		default:
			return err
		}
	}
}

func (c *Client) once(ctx context.Context, method, path string, payload []byte, out any) error {
	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.server+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("X-Bridget-Client", version.Version)
	req.Header.Set("X-Bridget-Label", c.label)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpc.Do(req)
	if err != nil {
		return &Error{network: true, Message: netMessage(err)}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return &Error{network: true, Message: netMessage(err)}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if out == nil {
			return nil
		}
		if err := json.Unmarshal(data, out); err != nil {
			return &Error{Status: resp.StatusCode, Code: "bad_response", Message: "the server's answer couldn't be read"}
		}
		return nil
	}
	e := &Error{Status: resp.StatusCode, Extra: map[string]any{}}
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(ra)); err == nil && n >= 0 {
			e.RetryAfter = time.Duration(n) * time.Second
		}
	}
	var m map[string]any
	if json.Unmarshal(data, &m) == nil {
		e.Code, _ = m["error"].(string)
		e.Message, _ = m["message"].(string)
		for k, v := range m {
			if k != "error" && k != "message" {
				e.Extra[k] = v
			}
		}
	}
	return e
}

func netMessage(err error) string {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "timed out"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed out"
	}
	return "network error"
}

const base = "/api/context/sync/v1"

func (c *Client) State(ctx context.Context, allowDeletes bool) (StateResp, error) {
	var r StateResp
	q := "0"
	if allowDeletes {
		q = "1"
	}
	err := c.do(ctx, http.MethodGet, base+"/state?allow_deletes="+q, nil, &r)
	if err == nil {
		err = checkPaths(r.paths()...)
	}
	if err != nil {
		return StateResp{}, err
	}
	fillLimits(&r.Limits)
	return r, nil
}

func fillLimits(l *Limits) {
	d := DefaultLimits
	if l.MaxFileBytes == 0 {
		l.MaxFileBytes = d.MaxFileBytes
	}
	if l.DocumentMaxBytes == 0 {
		l.DocumentMaxBytes = d.DocumentMaxBytes
	}
	if l.CommitMaxFiles == 0 {
		l.CommitMaxFiles = d.CommitMaxFiles
	}
	if l.CommitMaxBodyBytes == 0 {
		l.CommitMaxBodyBytes = d.CommitMaxBodyBytes
	}
	if l.ReadMaxPaths == 0 {
		l.ReadMaxPaths = d.ReadMaxPaths
	}
	if l.DownloadMaxPaths == 0 {
		l.DownloadMaxPaths = d.DownloadMaxPaths
	}
}

func (c *Client) Read(ctx context.Context, paths []string) (ReadResp, error) {
	var r ReadResp
	err := c.do(ctx, http.MethodPost, base+"/read", map[string]any{"paths": paths}, &r)
	if err == nil {
		err = checkPaths(r.paths()...)
	}
	if err != nil {
		return ReadResp{}, err
	}
	return r, nil
}

func (c *Client) Commit(ctx context.Context, syncID string, changes []Change) (CommitResp, error) {
	var r CommitResp
	err := c.do(ctx, http.MethodPost, base+"/commit", map[string]any{"sync_id": syncID, "changes": changes}, &r)
	if err == nil {
		err = checkPaths(r.paths()...)
	}
	if err != nil {
		return CommitResp{}, err
	}
	return r, nil
}

// CommitBody is the exact request body Commit sends (used for size-based batching).
func CommitBody(syncID string, changes []Change) ([]byte, error) {
	return json.Marshal(map[string]any{"sync_id": syncID, "changes": changes})
}

func (c *Client) History(ctx context.Context, path string, limit int) (HistoryResp, error) {
	var r HistoryResp
	err := c.do(ctx, http.MethodPost, base+"/history", map[string]any{"path": path, "limit": limit}, &r)
	return r, err
}

func (c *Client) ReadAt(ctx context.Context, path, ver string) (ReadAtResp, error) {
	var r ReadAtResp
	err := c.do(ctx, http.MethodPost, base+"/read-at", map[string]any{"path": path, "version": ver}, &r)
	if err == nil {
		err = checkPaths(optional(r.Path)...)
	}
	if err != nil {
		return ReadAtResp{}, err
	}
	return r, nil
}

func (c *Client) Reserve(ctx context.Context, path, mime string, n int64) (ReserveResp, error) {
	var r ReserveResp
	err := c.do(ctx, http.MethodPost, base+"/documents/reserve", map[string]any{"path": path, "mime": mime, "bytes": n}, &r)
	return r, err
}

// PutUpload PUTs bytes to a presigned storage URL (no bearer token: it isn't our server).
// headers are the reserve reply's upload_headers, sent verbatim; without them the PUT carries
// Content-Type: mime, which is what older servers sign.
func (c *Client) PutUpload(ctx context.Context, uploadURL, mime string, headers map[string]string, body io.Reader, size int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, uploadURL, body)
	if err != nil {
		return err
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", mime)
	for k, v := range headers {
		switch strings.ToLower(k) {
		case "host":
		case "content-length": // net/http sends ContentLength itself; a different signed length can't succeed
			if v != strconv.FormatInt(size, 10) {
				return &Error{Status: 0, Code: "upload_failed", Message: "the document changed size while uploading"}
			}
		default:
			req.Header.Set(k, v)
		}
	}
	resp, err := c.httpc.Do(req)
	if err != nil {
		return &Error{network: true, Message: netMessage(err)}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 300 {
		return &Error{Status: resp.StatusCode, Code: "upload_failed", Message: "the document upload was refused"}
	}
	return nil
}

func (c *Client) Finalize(ctx context.Context, uploadID string, baseVersion *string) (FinalizeResp, error) {
	var r FinalizeResp
	err := c.do(ctx, http.MethodPost, base+"/documents/finalize", map[string]any{"upload_id": uploadID, "base_version": baseVersion}, &r)
	if err == nil {
		err = checkPaths(optional(r.Path)...)
	}
	if err != nil {
		return FinalizeResp{}, err
	}
	return r, nil
}

func (c *Client) Download(ctx context.Context, paths []string) (DownloadResp, error) {
	var r DownloadResp
	err := c.do(ctx, http.MethodPost, base+"/documents/download", map[string]any{"paths": paths}, &r)
	if err == nil {
		err = checkPaths(r.paths()...)
	}
	if err != nil {
		return DownloadResp{}, err
	}
	return r, nil
}

// Fetch GETs a storage URL (no bearer token). Status ≥ 300 → *Error with that status.
func (c *Client) Fetch(ctx context.Context, u string, max int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpc.Do(req)
	if err != nil {
		return nil, &Error{network: true, Message: netMessage(err)}
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil, &Error{Status: resp.StatusCode, Code: "fetch_failed"}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, &Error{network: true, Message: netMessage(err)}
	}
	if int64(len(b)) > max {
		return nil, errors.New("download larger than expected")
	}
	return b, nil
}

func (c *Client) DeleteDocument(ctx context.Context, syncID, path, baseVersion string) (DocDeleteResp, error) {
	var r DocDeleteResp
	err := c.do(ctx, http.MethodPost, base+"/documents/delete", map[string]any{"sync_id": syncID, "path": path, "base_version": baseVersion}, &r)
	return r, err
}

func (c *Client) ClaimTask(ctx context.Context, path, baseCommit string) (ClaimTaskResp, error) {
	var r ClaimTaskResp
	err := c.do(ctx, http.MethodPost, base+"/claim-task", map[string]any{"path": path, "base_commit": baseCommit}, &r)
	return r, err
}

func (c *Client) FolderClaim(ctx context.Context, folderID string, takeover bool) (FolderClaimResp, error) {
	var r FolderClaimResp
	err := c.do(ctx, http.MethodPost, base+"/folder-claim", map[string]any{"folder_id": folderID, "takeover": takeover}, &r)
	return r, err
}

// Projects sends this folder's code-project list, cleaned to the server's rules first.
func (c *Client) Projects(ctx context.Context, folderID string, ps []Project) (ProjectsResp, error) {
	var r ProjectsResp
	err := c.do(ctx, http.MethodPost, base+"/projects", map[string]any{"folder_id": folderID, "projects": CleanProjects(ps)}, &r)
	return r, err
}

func (c *Client) Brief(ctx context.Context, about, focus string) (string, error) {
	q := url.Values{}
	if about != "" {
		q.Set("about", about)
	}
	if focus != "" {
		q.Set("focus", focus)
	}
	p := base + "/brief"
	if len(q) > 0 {
		p += "?" + q.Encode()
	}
	var r briefResp
	err := c.do(ctx, http.MethodGet, p, nil, &r)
	return r.Text, err
}

// Exchange swaps a one-time code for the machine credential (form POST, no bearer).
func Exchange(ctx context.Context, httpc *http.Client, server, code, host string) (string, error) {
	if httpc == nil {
		httpc = &http.Client{Timeout: 30 * time.Second}
	}
	form := url.Values{"code": {code}, "host": {host}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(server, "/")+"/api/context/exchange", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Bridget-Client", version.Version)
	resp, err := httpc.Do(req)
	if err != nil {
		return "", &Error{network: true, Message: netMessage(err)}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != 200 {
		return "", &Error{Status: resp.StatusCode, Code: "exchange_failed", Message: "That setup code didn't work. It works once, within 5 minutes; ask for a new one."}
	}
	return string(b), nil
}

// Changes is GET /v1/changes (the background app's change check). A non-holder gets 409
// claim_held (IsClaimHeld).
func (c *Client) Changes(ctx context.Context, folderID string) (ChangesResp, error) {
	var r ChangesResp
	err := c.do(ctx, http.MethodGet, base+"/changes?folder_id="+url.QueryEscape(folderID), nil, &r)
	if err != nil {
		return ChangesResp{}, err
	}
	return r, nil
}

// Health is POST /v1/health: the background app's report for folderID. It sends
// exactly one of unlinked, agent "off" or conditions; a body with more than one set returns
// ErrHealthBody without sending. A 400 means the body was refused and must not be retried; a
// non-holder gets 409 claim_held (IsClaimHeld).
func (c *Client) Health(ctx context.Context, folderID string, h HealthBody) error {
	body := map[string]any{"folder_id": folderID}
	switch {
	case h.Unlinked && !h.AgentOff && h.Conditions == nil:
		body["unlinked"] = true
	case h.AgentOff && !h.Unlinked && h.Conditions == nil:
		body["agent"] = "off"
	case !h.Unlinked && !h.AgentOff:
		if h.Conditions == nil {
			body["conditions"] = Conditions{}
		} else {
			body["conditions"] = h.Conditions
		}
	default:
		return ErrHealthBody
	}
	return c.do(ctx, http.MethodPost, base+"/health", body, nil)
}
