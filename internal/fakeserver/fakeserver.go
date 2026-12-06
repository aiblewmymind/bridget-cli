// Package fakeserver is an in-process fake of mcp's /api/context/sync/v1 contract with
// the helper's protocol-3 semantics. Every later task's tests
// run against it.
package fakeserver

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/hash"
)

// TextBudget is COMMIT_TEXT_BUDGET_BYTES.
const TextBudget = 4194304

type commit struct {
	id      string
	gen     int64
	at      int64
	files   map[string]string // path -> blob oid
	authors map[string]string // path -> last author
	changed map[string]string // path -> added|modified|deleted (this commit)
	author  string
}

type doc struct {
	version int
	data    []byte
	mime    string
	sha     *string
	updated time.Time
}

type upload struct {
	path, mime string
	bytes      int64
	data       []byte
	put        bool
	used       bool
}

type run struct {
	deletes int
	allow   bool
	tracked int
}

type fault struct {
	status int
	code   string
}

type claim struct {
	holder   string
	lastSeen time.Time
	stale    bool
}

// Server is the fake. Exported fields are settings tests may change before or between calls.
type Server struct {
	mu sync.Mutex
	ts *httptest.Server

	Token            string
	Pro              bool
	Enabled          bool
	MinClientVersion string
	GuardLimit       int // 0 → contract formula
	MaxFileBytes     int64
	ServerOwned      []string
	BriefText        string
	BriefDelay       time.Duration
	CommitDelay      time.Duration
	ExchangeCode     string
	ExchangeHost     string
	Truncated        bool
	DocTypes         *api.DocumentTypes
	OmitTextAbove    int // test knob: responses carry text_omitted past this many text bytes (0 → TextBudget)
	NoSHA256         map[string]bool
	// QuotaFull: document finalize answers {outcome: refused, reason: quota} (the workspace cap).
	QuotaFull bool
	// OldTokens are credentials still accepted besides Token (an earlier link's).
	OldTokens []string

	blobs   map[string][]byte
	all     [][]byte
	commits []*commit
	docs    map[string]*doc
	uploads map[string]*upload
	runs    map[string]*run
	faults  map[string][]fault
	mayHave map[string]int

	byPath   map[string][][]byte
	claims   map[string]*claim // folder id -> holder
	projects map[string][]api.Project
	Calls    map[string]int
	clock    int64
	// docsChangedAt is context_repos.documents_changed_at: stamped by finalize and delete.
	docsChangedAt *time.Time
	health        map[string][]api.HealthBody // folder id -> posted bodies, oldest first
	events        []string                    // "exchange", "health unlinked <token>", in order
}

// Events lists exchanges and unlinked health posts (with the credential used), in order.
func (s *Server) Events() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.events...)
}

// New starts the fake on a local httptest server.
func New() *Server {
	s := &Server{
		Token: "test-token", Pro: true, Enabled: true, MinClientVersion: "0.0.0",
		MaxFileBytes: 1048576, ServerOwned: []string{"bridget-documents.md", "bridget-projects.md"},
		BriefText: "BRIEF", ExchangeCode: "good-code", ExchangeHost: "dev-context.example.com",
		blobs: map[string][]byte{}, docs: map[string]*doc{}, uploads: map[string]*upload{},
		runs: map[string]*run{}, faults: map[string][]fault{}, mayHave: map[string]int{},
		claims: map[string]*claim{}, projects: map[string][]api.Project{}, Calls: map[string]int{},
		NoSHA256: map[string]bool{}, clock: 1764300000, health: map[string][]api.HealthBody{},
	}
	s.commits = []*commit{{id: "", gen: 0, files: map[string]string{}, authors: map[string]string{}, changed: map[string]string{}}}
	s.ts = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

// URL is the fake's origin.
func (s *Server) URL() string { return s.ts.URL }

// Close stops it.
func (s *Server) Close() { s.ts.Close() }

// HTTPClient returns the client tests should use.
func (s *Server) HTTPClient() *http.Client { return s.ts.Client() }

// FailNext makes the next call to route ("commit", "state", …) answer status/code once.
func (s *Server) FailNext(route string, status int, code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults[route] = append(s.faults[route], fault{status, code})
}

// MayHaveSavedNext applies the next commit, then answers 503 may_have_saved.
func (s *Server) MayHaveSavedNext() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mayHave["commit"]++
}

// HoldClaim makes another computer hold folderID.
func (s *Server) HoldClaim(folderID, holder string, stale bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.claims[folderID] = &claim{holder: holder, lastSeen: time.Unix(s.clock, 0), stale: stale}
}

// ReleaseClaim frees a folder's claim (as a revoke would).
func (s *Server) ReleaseClaim(folderID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.claims, folderID)
	delete(s.projects, folderID)
}

// ProjectsFor returns the list stored for a folder.
func (s *Server) ProjectsFor(folderID string) []api.Project {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.projects[folderID]
}

// AllContents is every text blob and document ever stored (oracle for the no-loss test).
func (s *Server) AllContents() [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([][]byte, len(s.all))
	copy(out, s.all)
	return out
}

func (s *Server) remember(b []byte) { s.rememberAt("", b) }

func (s *Server) rememberAt(path string, b []byte) {
	c := make([]byte, len(b))
	copy(c, b)
	s.all = append(s.all, c)
	if path != "" {
		if s.byPath == nil {
			s.byPath = map[string][][]byte{}
		}
		s.byPath[path] = append(s.byPath[path], c)
	}
}

// ContentsFor is every version ever stored at path (text and documents).
func (s *Server) ContentsFor(path string) [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]byte(nil), s.byPath[path]...)
}

func (s *Server) head() *commit { return s.commits[len(s.commits)-1] }

func (s *Server) newID() string {
	var b [20]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (s *Server) tick() int64 { s.clock += 60; return s.clock }

// commitFiles writes a new commit applying sets (text) and deletes, as author.
func (s *Server) commitFiles(sets map[string][]byte, deletes []string, author string) *commit {
	h := s.head()
	n := &commit{id: s.newID(), gen: h.gen + 1, at: s.tick(), files: map[string]string{}, authors: map[string]string{}, changed: map[string]string{}, author: author}
	for k, v := range h.files {
		n.files[k] = v
	}
	for k, v := range h.authors {
		n.authors[k] = v
	}
	for _, p := range deletes {
		if _, ok := n.files[p]; ok {
			delete(n.files, p)
			n.changed[p] = "deleted"
		}
	}
	for p, b := range sets {
		oid := hash.BlobOID(b)
		s.blobs[oid] = append([]byte(nil), b...)
		s.rememberAt(p, b)
		if _, ok := n.files[p]; ok {
			n.changed[p] = "modified"
		} else {
			n.changed[p] = "added"
		}
		n.files[p] = oid
		n.authors[p] = author
	}
	s.commits = append(s.commits, n)
	return n
}

// Author is who last changed path at the head commit ("" when unknown).
func (s *Server) Author(path string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commits[len(s.commits)-1].authors[path]
}

// SetFile writes path on the server as author ("another AI").
func (s *Server) SetFile(path, text, author string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commitFiles(map[string][]byte{path: []byte(text)}, nil, author).id
}

// SetRaw writes raw bytes (e.g. not valid text) as author.
func (s *Server) SetRaw(path string, b []byte, author string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commitFiles(map[string][]byte{path: b}, nil, author).id
}

// DeleteFile deletes path on the server.
func (s *Server) DeleteFile(path, author string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commitFiles(nil, []string{path}, author)
}

// File returns the head text of path.
func (s *Server) File(path string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	oid, ok := s.head().files[path]
	if !ok {
		return "", false
	}
	return string(s.blobs[oid]), true
}

// Files returns every head path.
func (s *Server) Files() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for p, oid := range s.head().files {
		out[p] = string(s.blobs[oid])
	}
	return out
}

// HeadID is the head commit id.
func (s *Server) HeadID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.head().id
}

// SetDoc stores a document.
func (s *Server) SetDoc(path string, data []byte, mime string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setDoc(path, data, mime)
}

func (s *Server) setDoc(path string, data []byte, mime string) string {
	d := s.docs[path]
	if d == nil {
		d = &doc{}
		s.docs[path] = d
	}
	d.version++
	d.data = append([]byte(nil), data...)
	d.mime = mime
	sh := hash.SHA256Bytes(data)
	d.sha = &sh
	d.updated = time.Unix(s.tick(), 0)
	s.stampDocs(d.updated)
	s.rememberAt(path, data)
	return fmt.Sprintf("d%d", d.version)
}

// Doc returns a document's bytes.
func (s *Server) Doc(path string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.docs[path]
	if d == nil {
		return nil, false
	}
	return d.data, true
}

// DeleteDoc removes a document on the server.
func (s *Server) DeleteDoc(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.docs, path)
	s.stampDocs(time.Unix(s.tick(), 0))
}

func (s *Server) stampDocs(t time.Time) { s.docsChangedAt = &t }

// HealthPosts returns every /v1/health body accepted for folderID, oldest first.
func (s *Server) HealthPosts(folderID string) []api.HealthBody {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]api.HealthBody(nil), s.health[folderID]...)
}

func (s *Server) commitByID(id string) *commit {
	for _, c := range s.commits {
		if c.id == id && id != "" {
			return c
		}
	}
	return nil
}

// ---------- HTTP ----------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func errJSON(w http.ResponseWriter, status int, code string, extra map[string]any) {
	m := map[string]any{"error": code, "message": "fake: " + code}
	for k, v := range extra {
		m[k] = v
	}
	if status == 503 || status == 429 {
		w.Header().Set("Retry-After", "0")
	}
	writeJSON(w, status, m)
}

var semverRE = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)`)

// semverLess compares x.y.z prefixes; anything unparsable counts as 0.0.0.
func semverLess(a, b string) bool {
	pa, pb := semverRE.FindStringSubmatch(a), semverRE.FindStringSubmatch(b)
	for i := 1; i <= 3; i++ {
		var x, y int
		if pa != nil {
			x, _ = strconv.Atoi(pa[i])
		}
		if pb != nil {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			return x < y
		}
	}
	return false
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	switch {
	case path == "/api/context/exchange":
		s.exchange(w, r)
		return
	case strings.HasPrefix(path, "/storage/up/"):
		s.storagePut(w, r)
		return
	case strings.HasPrefix(path, "/storage/doc/"):
		s.storageGet(w, r)
		return
	case path == "/bridget/verify-pins.json":
		http.NotFound(w, r)
		return
	}
	const pre = "/api/context/sync/v1/"
	if !strings.HasPrefix(path, pre) {
		http.NotFound(w, r)
		return
	}
	route := strings.TrimPrefix(path, pre)
	s.mu.Lock()
	s.Calls[route]++
	s.mu.Unlock()

	// /v1/health is exempt from the version gate (an outdated helper reports update_available).
	if v := r.Header.Get("X-Bridget-Client"); route != "health" && (v == "" || semverLess(v, s.MinClientVersion)) {
		errJSON(w, 426, "update_required", map[string]any{"min_client_version": s.MinClientVersion})
		return
	}
	if !s.Enabled {
		errJSON(w, 403, "disabled", nil)
		return
	}
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !bearer || !s.tokenOK(token) {
		errJSON(w, 401, "signed_out", nil)
		return
	}
	s.mu.Lock()
	if fs := s.faults[route]; len(fs) > 0 {
		f := fs[0]
		s.faults[route] = fs[1:]
		s.mu.Unlock()
		errJSON(w, f.status, f.code, map[string]any{"what": "sync", "count": 0, "limit": 0})
		return
	}
	s.mu.Unlock()
	writes := map[string]bool{"commit": true, "documents/reserve": true, "documents/finalize": true, "documents/delete": true, "claim-task": true, "projects": true}
	if writes[route] && !s.Pro {
		errJSON(w, 403, "pro_required", nil)
		return
	}
	var body map[string]json.RawMessage
	var raw []byte
	if r.Method == http.MethodPost {
		b, _ := io.ReadAll(r.Body)
		raw = b
		if len(b) > 6291456 && route == "commit" {
			errJSON(w, 413, "too_large", map[string]any{"limit": 6291456})
			return
		}
		_ = json.Unmarshal(b, &body)
	}
	label := r.Header.Get("X-Bridget-Label")
	switch route {
	case "state":
		s.state(w, r)
	case "read":
		s.read(w, body)
	case "commit":
		if s.CommitDelay > 0 {
			select {
			case <-time.After(s.CommitDelay):
			case <-r.Context().Done():
				return
			}
		}
		s.commit(w, body, label)
	case "history":
		s.history(w, body)
	case "read-at":
		s.readAt(w, body)
	case "documents/reserve":
		s.reserve(w, body)
	case "documents/finalize":
		s.finalize(w, body)
	case "documents/download":
		s.download(w, body)
	case "documents/delete":
		s.docDelete(w, body)
	case "claim-task":
		s.claimTask(w, body, label)
	case "folder-claim":
		s.folderClaim(w, body)
	case "projects":
		s.setProjects(w, body)
	case "changes":
		s.changes(w, r)
	case "health":
		s.healthPost(w, raw, token)
	case "brief":
		if s.BriefDelay > 0 {
			select {
			case <-time.After(s.BriefDelay):
			case <-r.Context().Done():
				return
			}
		}
		writeJSON(w, 200, map[string]any{"text": s.BriefText})
	default:
		http.NotFound(w, r)
	}
}

func str(m map[string]json.RawMessage, k string) string {
	var v string
	_ = json.Unmarshal(m[k], &v)
	return v
}

func strPtr(m map[string]json.RawMessage, k string) *string {
	raw, ok := m[k]
	if !ok || string(raw) == "null" {
		return nil
	}
	var v string
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	return &v
}

func sp(s string) *string { return &s }

func (s *Server) exchange(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	if r.PostForm.Get("code") != s.ExchangeCode {
		http.Error(w, "not found", 404)
		return
	}
	s.mu.Lock()
	s.events = append(s.events, "exchange")
	s.mu.Unlock()
	fmt.Fprintf(w, "protocol=https\nhost=%s\nusername=amplifiers\npassword=%s\n\n", s.ExchangeHost, s.Token)
}

func (s *Server) guardLimit(tracked int) int {
	if s.GuardLimit > 0 {
		return s.GuardLimit
	}
	l := tracked * 25 / 100
	if l > 20 {
		l = 20
	}
	if l < 1 {
		l = 1
	}
	return l
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.head()
	tracked := len(h.files) + len(s.docs)
	id := s.newID()
	allow := r.URL.Query().Get("allow_deletes") == "1"
	s.runs[id] = &run{allow: allow, tracked: tracked}
	resp := api.StateResp{
		SyncID: id, ExpiresAt: time.Now().Add(15 * time.Minute).UTC().Format(time.RFC3339),
		MinClientVersion: s.MinClientVersion,
		Head:             api.Head{Generation: h.gen, Truncated: s.Truncated},
		ServerOwned:      s.ServerOwned, Excludes: []string{},
		Limits:        api.Limits{MaxFileBytes: s.MaxFileBytes, DocumentMaxBytes: 52428800, CommitMaxFiles: 50, CommitMaxBodyBytes: 6291456, ReadMaxPaths: 25, DownloadMaxPaths: 25},
		DeleteGuard:   api.DeleteGuard{Limit: s.guardLimit(tracked), Tracked: tracked, AllowDeletes: allow},
		DocumentTypes: s.DocTypes,
		Files:         []api.FileEntry{}, Documents: []api.DocEntry{},
	}
	if h.id != "" {
		resp.Head.Version = sp(h.id)
	}
	for p, oid := range h.files {
		resp.Files = append(resp.Files, api.FileEntry{Path: p, BlobOID: oid, Size: int64(len(s.blobs[oid]))})
	}
	sort.Slice(resp.Files, func(i, j int) bool { return resp.Files[i].Path < resp.Files[j].Path })
	for p, d := range s.docs {
		e := api.DocEntry{Path: p, Version: fmt.Sprintf("d%d", d.version), Bytes: int64(len(d.data)), Mime: d.mime, SHA256: d.sha, UpdatedAt: d.updated.UTC().Format(time.RFC3339)}
		if s.NoSHA256[p] {
			e.SHA256 = nil
		}
		resp.Documents = append(resp.Documents, e)
	}
	sort.Slice(resp.Documents, func(i, j int) bool { return resp.Documents[i].Path < resp.Documents[j].Path })
	writeJSON(w, 200, resp)
}

func isText(b []byte, max int64) bool {
	return int64(len(b)) <= max && utf8.Valid(b) && !strings.ContainsRune(string(b), 0)
}

func (s *Server) read(w http.ResponseWriter, body map[string]json.RawMessage) {
	var paths []string
	_ = json.Unmarshal(body["paths"], &paths)
	if len(paths) == 0 || len(paths) > 25 {
		errJSON(w, 400, "bad_request", map[string]any{"field": "paths"})
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.head()
	resp := api.ReadResp{Version: h.id, Generation: h.gen}
	for _, p := range paths {
		oid, ok := h.files[p]
		if !ok {
			resp.Items = append(resp.Items, api.ReadItem{Path: p, Kind: "missing"})
			continue
		}
		b := s.blobs[oid]
		if !isText(b, s.MaxFileBytes) {
			reason := "not_text"
			if int64(len(b)) > s.MaxFileBytes {
				reason = "too_large"
			}
			resp.Items = append(resp.Items, api.ReadItem{Path: p, Kind: "unreadable", Reason: reason, BlobOID: oid, Size: int64(len(b)), LastAuthor: h.authors[p]})
			continue
		}
		t := string(b)
		resp.Items = append(resp.Items, api.ReadItem{Path: p, Kind: "file", Text: &t, BlobOID: oid, LastAuthor: h.authors[p], LastCommitAt: h.at})
	}
	writeJSON(w, 200, resp)
}

// gitRefusedName: names git won't store in a tree (.git look-alikes).
func gitRefusedName(p string) bool {
	for _, c := range strings.Split(p, "/") {
		l := strings.ToLower(strings.TrimRight(c, ". "))
		l = strings.ReplaceAll(l, "‌", "")
		if l == ".git" || l == "git~1" {
			return true
		}
	}
	return false
}

func statusOf(text string) (string, bool) {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "status:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "status:")), true
		}
		if line == "" {
			break
		}
	}
	return "", false
}

func isTaskText(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "task:") {
			return true
		}
	}
	return false
}

func (s *Server) commit(w http.ResponseWriter, body map[string]json.RawMessage, label string) {
	syncID := str(body, "sync_id")
	var changes []api.Change
	_ = json.Unmarshal(body["changes"], &changes)
	s.mu.Lock()
	defer s.mu.Unlock()
	rn := s.runs[syncID]
	if rn == nil {
		errJSON(w, 404, "not_found", map[string]any{"what": "sync"})
		return
	}
	if len(changes) == 0 || len(changes) > 50 {
		errJSON(w, 413, "too_large", map[string]any{"limit": 50})
		return
	}
	seen := map[string]bool{}
	for _, c := range changes {
		if seen[c.Path] {
			errJSON(w, 400, "bad_request", map[string]any{"field": "changes"})
			return
		}
		seen[c.Path] = true
	}
	if label == "" {
		label = "Folder"
	}
	h := s.head()
	results := make([]api.CommitResult, len(changes))
	sets := map[string][]byte{}
	var dels []string
	owned := map[string]bool{}
	for _, p := range s.ServerOwned {
		owned[p] = true
	}
	for i, c := range changes {
		res := api.CommitResult{Path: c.Path}
		var base *commit
		if c.BaseCommit != nil {
			base = s.commitByID(*c.BaseCommit)
		}
		headOID, inHead := h.files[c.Path]
		headText := s.blobs[headOID]
		switch {
		case gitRefusedName(c.Path) || owned[c.Path]:
			res.Outcome, res.Reason = "refused", "path"
		case c.Text == nil && c.BaseCommit == nil:
			res.Outcome, res.Reason = "refused", "bad_base"
		case c.BaseCommit != nil && base == nil:
			res.Outcome, res.Reason = "refused", "bad_base"
		case c.Text == nil: // delete
			baseOID, inBase := base.files[c.Path]
			switch {
			case !inBase && inHead:
				res.Outcome, res.Reason = "conflict", "exists"
				res.CurrentBlobOID = sp(headOID)
				res.Current = sp(string(headText))
				res.LastAuthor = sp(h.authors[c.Path])
			case !inHead:
				res.Outcome = "unchanged"
			case headOID == baseOID:
				res.Outcome = "deleted"
				dels = append(dels, c.Path)
			default:
				res.Outcome, res.Reason = "conflict", "delete_modify"
				res.CurrentBlobOID = sp(headOID)
				res.Current = sp(string(headText))
				res.LastAuthor = sp(h.authors[c.Path])
			}
		default: // upload
			local := []byte(*c.Text)
			if int64(len(local)) > s.MaxFileBytes {
				res.Outcome, res.Reason = "refused", "too_large"
				break
			}
			if inHead && !isText(headText, s.MaxFileBytes) {
				res.Outcome, res.Reason = "refused", "not_text"
				break
			}
			if inHead && string(headText) == string(local) {
				res.Outcome = "unchanged"
				res.BlobOID = sp(headOID)
				break
			}
			var baseText []byte
			inBase := false
			if base != nil {
				var bo string
				bo, inBase = base.files[c.Path]
				baseText = s.blobs[bo]
			}
			switch {
			case !inBase && !inHead:
				res.Outcome = "saved"
				sets[c.Path] = local
				res.BlobOID = sp(hash.BlobOID(local))
			case !inBase && inHead:
				res.Outcome, res.Reason = "conflict", "exists"
				res.CurrentBlobOID = sp(headOID)
				res.Current = sp(string(headText))
				res.LastAuthor = sp(h.authors[c.Path])
			case inBase && !inHead:
				res.Outcome, res.Reason = "conflict", "delete_modify"
				res.LastAuthor = sp(h.authors[c.Path])
			case string(baseText) == string(headText):
				res.Outcome = "saved"
				sets[c.Path] = local
				res.BlobOID = sp(hash.BlobOID(local))
			default:
				// task status guard
				if isTaskText(string(headText)) {
					bs, _ := statusOf(string(baseText))
					hs, _ := statusOf(string(headText))
					ls, _ := statusOf(string(local))
					if bs != hs && ls != hs {
						res.Outcome, res.Reason = "conflict", "guarded_field"
						res.CurrentBlobOID = sp(headOID)
						res.Current = sp(string(headText))
						res.LastAuthor = sp(h.authors[c.Path])
						break
					}
				}
				merged, ok := Merge3(string(baseText), string(headText), string(local))
				switch {
				case !ok:
					res.Outcome, res.Reason = "conflict", "content"
					res.CurrentBlobOID = sp(headOID)
					res.Current = sp(string(headText))
					res.LastAuthor = sp(h.authors[c.Path])
				case merged == string(headText):
					res.Outcome = "merged" // no write: head already holds every change
					res.BlobOID = sp(headOID)
					res.Text = sp(merged)
				case merged == string(local):
					res.Outcome = "saved"
					sets[c.Path] = local
					res.BlobOID = sp(hash.BlobOID(local))
				default:
					res.Outcome = "merged"
					sets[c.Path] = []byte(merged)
					res.BlobOID = sp(hash.BlobOID([]byte(merged)))
					res.Text = sp(merged)
				}
			}
		}
		results[i] = res
	}
	// deletion guard across the pass
	if len(dels) > 0 {
		limit := s.guardLimit(rn.tracked)
		if (rn.deletes+len(dels) > limit && !rn.allow) || (s.Truncated && !rn.allow) {
			errJSON(w, 409, "mass_delete", map[string]any{"count": rn.deletes + len(dels), "limit": limit})
			return
		}
		rn.deletes += len(dels)
	}
	// text budget
	budget := TextBudget
	if s.OmitTextAbove > 0 {
		budget = s.OmitTextAbove
	}
	used := 0
	for i := range results {
		r := &results[i]
		if r.Outcome == "merged" && r.Text != nil {
			if used+len(*r.Text) > budget {
				r.Text = nil
				r.TextOmitted = true
			} else {
				used += len(*r.Text)
			}
		}
		if r.Outcome == "conflict" && r.Current != nil {
			if used+len(*r.Current) > budget {
				r.Current = nil
				r.TextOmitted = true
			} else {
				used += len(*r.Current)
			}
		}
	}
	resp := api.CommitResp{Generation: h.gen, Results: results}
	if len(sets) > 0 || len(dels) > 0 {
		n := s.commitFiles(sets, dels, label)
		resp.Wrote = true
		resp.Generation = n.gen
		resp.Version = sp(n.id)
	} else if h.id != "" {
		resp.Version = sp(h.id)
	}
	if s.mayHave["commit"] > 0 {
		s.mayHave["commit"]--
		errJSON(w, 503, "may_have_saved", nil)
		return
	}
	writeJSON(w, 200, resp)
}

func (s *Server) history(w http.ResponseWriter, body map[string]json.RawMessage) {
	p := str(body, "path")
	var limit int
	_ = json.Unmarshal(body["limit"], &limit)
	if limit <= 0 {
		limit = 20
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	resp := api.HistoryResp{Entries: []api.HistoryEntry{}}
	if h := s.head(); h.id != "" {
		resp.Version = sp(h.id)
	}
	for i := len(s.commits) - 1; i >= 1 && len(resp.Entries) < limit; i-- {
		c := s.commits[i]
		ch, ok := c.changed[p]
		if !ok {
			continue
		}
		e := api.HistoryEntry{Version: c.id, At: c.at, Author: c.author, Change: ch}
		if oid, ok := c.files[p]; ok {
			e.BlobOID = sp(oid)
			n := int64(len(s.blobs[oid]))
			e.Size = &n
		}
		resp.Entries = append(resp.Entries, e)
	}
	writeJSON(w, 200, resp)
}

func (s *Server) readAt(w http.ResponseWriter, body map[string]json.RawMessage) {
	p, v := str(body, "path"), str(body, "version")
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.commitByID(v)
	if c == nil {
		writeJSON(w, 200, api.ReadAtResp{Kind: "invalid", Reason: "bad_version"})
		return
	}
	oid, ok := c.files[p]
	if !ok {
		writeJSON(w, 200, api.ReadAtResp{Kind: "missing"})
		return
	}
	b := s.blobs[oid]
	if !isText(b, s.MaxFileBytes) {
		writeJSON(w, 200, api.ReadAtResp{Kind: "unreadable", Reason: "not_text", BlobOID: oid, Size: int64(len(b))})
		return
	}
	t := string(b)
	writeJSON(w, 200, api.ReadAtResp{Path: p, Kind: "file", Text: &t, BlobOID: oid})
}

func (s *Server) reserve(w http.ResponseWriter, body map[string]json.RawMessage) {
	p, mime := str(body, "path"), str(body, "mime")
	var n int64
	_ = json.Unmarshal(body["bytes"], &n)
	s.mu.Lock()
	defer s.mu.Unlock()
	if n > 52428800 {
		errJSON(w, 413, "too_large", map[string]any{"limit": 52428800})
		return
	}
	if _, ok := s.head().files[p]; ok {
		errJSON(w, 409, "kind_clash", nil)
		return
	}
	id := s.newID()
	s.uploads[id] = &upload{path: p, mime: mime, bytes: n}
	// Like R2: the slot is signed with these headers and a PUT without them is refused.
	writeJSON(w, 200, api.ReserveResp{UploadID: id, UploadURL: s.ts.URL + "/storage/up/" + id, ExpiresAt: time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
		UploadHeaders: map[string]string{"content-type": mime, "cache-control": "private, max-age=0"}})
}

func (s *Server) storagePut(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/storage/up/")
	b, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.uploads[id]
	if u == nil || r.Header.Get("Content-Type") != u.mime || r.Header.Get("Cache-Control") != "private, max-age=0" || r.ContentLength != u.bytes {
		http.Error(w, "signature mismatch", 403)
		return
	}
	u.data, u.put = b, true
	w.WriteHeader(200)
}

func (s *Server) finalize(w http.ResponseWriter, body map[string]json.RawMessage) {
	id := str(body, "upload_id")
	base := strPtr(body, "base_version")
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.uploads[id]
	if u == nil || u.used {
		writeJSON(w, 200, api.FinalizeResp{Outcome: "expired"})
		return
	}
	if !u.put {
		writeJSON(w, 200, api.FinalizeResp{Outcome: "not_uploaded"})
		return
	}
	u.used = true
	if s.QuotaFull {
		writeJSON(w, 200, api.FinalizeResp{Outcome: "refused", Path: u.path, Reason: "quota"})
		return
	}
	d := s.docs[u.path]
	if d != nil {
		cur := fmt.Sprintf("d%d", d.version)
		if base == nil || *base != cur {
			writeJSON(w, 200, api.FinalizeResp{Outcome: "conflict", Path: u.path, CurrentVersion: cur})
			return
		}
	}
	v := s.setDoc(u.path, u.data, u.mime)
	writeJSON(w, 200, api.FinalizeResp{Outcome: "saved", Path: u.path, Version: v})
}

func (s *Server) download(w http.ResponseWriter, body map[string]json.RawMessage) {
	var paths []string
	_ = json.Unmarshal(body["paths"], &paths)
	s.mu.Lock()
	defer s.mu.Unlock()
	resp := api.DownloadResp{}
	for _, p := range paths {
		d := s.docs[p]
		if d == nil {
			resp.Items = append(resp.Items, api.DownloadItem{Path: p, Missing: true})
			continue
		}
		it := api.DownloadItem{Path: p, Version: fmt.Sprintf("d%d", d.version), URL: s.ts.URL + "/storage/doc/" + hex.EncodeToString([]byte(p)) + "?v=" + strconv.Itoa(d.version), Bytes: int64(len(d.data)), SHA256: d.sha}
		if s.NoSHA256[p] {
			it.SHA256 = nil
		}
		resp.Items = append(resp.Items, it)
	}
	writeJSON(w, 200, resp)
}

// TamperDoc makes the storage URL for path serve different bytes than the recorded sha256.
func (s *Server) TamperDoc(path string, b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d := s.docs[path]; d != nil {
		d.data = b
	}
}

func (s *Server) storageGet(w http.ResponseWriter, r *http.Request) {
	raw, _ := hex.DecodeString(strings.TrimPrefix(r.URL.Path, "/storage/doc/"))
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.faults["storage"]; len(f) > 0 {
		s.faults["storage"] = f[1:]
		http.Error(w, "expired", f[0].status)
		return
	}
	d := s.docs[string(raw)]
	if d == nil {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write(d.data)
}

func (s *Server) docDelete(w http.ResponseWriter, body map[string]json.RawMessage) {
	syncID, p, bv := str(body, "sync_id"), str(body, "path"), str(body, "base_version")
	s.mu.Lock()
	defer s.mu.Unlock()
	rn := s.runs[syncID]
	if rn == nil {
		errJSON(w, 404, "not_found", map[string]any{"what": "sync"})
		return
	}
	d := s.docs[p]
	if d == nil {
		writeJSON(w, 200, api.DocDeleteResp{Outcome: "not_found"})
		return
	}
	cur := fmt.Sprintf("d%d", d.version)
	if cur != bv {
		writeJSON(w, 200, api.DocDeleteResp{Outcome: "conflict", CurrentVersion: cur})
		return
	}
	limit := s.guardLimit(rn.tracked)
	if rn.deletes+1 > limit && !rn.allow {
		errJSON(w, 409, "mass_delete", map[string]any{"count": rn.deletes + 1, "limit": limit})
		return
	}
	rn.deletes++
	delete(s.docs, p)
	s.stampDocs(time.Unix(s.tick(), 0))
	writeJSON(w, 200, api.DocDeleteResp{Outcome: "deleted"})
}

func (s *Server) claimTask(w http.ResponseWriter, body map[string]json.RawMessage, label string) {
	p := str(body, "path")
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.head()
	oid, ok := h.files[p]
	if !ok {
		writeJSON(w, 200, api.ClaimTaskResp{Outcome: "missing"})
		return
	}
	text := string(s.blobs[oid])
	if !isTaskText(text) {
		writeJSON(w, 200, api.ClaimTaskResp{Outcome: "not_a_task"})
		return
	}
	st, _ := statusOf(text)
	if st != "open" {
		writeJSON(w, 200, api.ClaimTaskResp{Outcome: "taken", Status: st, By: h.authors[p]})
		return
	}
	nt := strings.Replace(text, "status: open", "status: doing", 1)
	n := s.commitFiles(map[string][]byte{p: []byte(nt)}, nil, label)
	writeJSON(w, 200, api.ClaimTaskResp{Outcome: "claimed", Version: n.id})
}

func (s *Server) folderClaim(w http.ResponseWriter, body map[string]json.RawMessage) {
	id := str(body, "folder_id")
	var takeover bool
	_ = json.Unmarshal(body["takeover"], &takeover)
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.claims[id]
	switch {
	case c == nil:
		s.claims[id] = &claim{holder: "this"}
		writeJSON(w, 200, api.FolderClaimResp{Outcome: "claimed"})
	case c.holder == "this":
		writeJSON(w, 200, api.FolderClaimResp{Outcome: "yours"})
	case takeover && c.stale:
		s.claims[id] = &claim{holder: "this"}
		delete(s.projects, id)
		writeJSON(w, 200, api.FolderClaimResp{Outcome: "claimed"})
	default:
		errJSON(w, 409, "claim_held", map[string]any{"holder": c.holder, "last_seen_at": c.lastSeen.UTC().Format(time.RFC3339), "stale": c.stale})
	}
}

func (s *Server) setProjects(w http.ResponseWriter, body map[string]json.RawMessage) {
	id := str(body, "folder_id")
	var ps []api.Project
	_ = json.Unmarshal(body["projects"], &ps)
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.claims[id]; c == nil || c.holder != "this" {
		h := ""
		if c != nil {
			h = c.holder
		}
		errJSON(w, 409, "claim_held", map[string]any{"holder": h, "stale": false})
		return
	}
	if len(ps) > 100 {
		errJSON(w, 400, "bad_request", map[string]any{"field": "projects"})
		return
	}
	for i, p := range ps {
		if utf8.RuneCountInString(p.Path) > 300 || strings.ContainsAny(p.Path, "\r\n") {
			errJSON(w, 400, "bad_request", map[string]any{"field": fmt.Sprintf("projects[%d].path", i)})
			return
		}
		if p.Address != nil && (utf8.RuneCountInString(*p.Address) > 200 || !api.AddressRE.MatchString(*p.Address)) {
			errJSON(w, 400, "bad_request", map[string]any{"field": fmt.Sprintf("projects[%d].address", i)})
			return
		}
		if p.LastChange != nil && (utf8.RuneCountInString(*p.LastChange) > 80 || strings.ContainsAny(*p.LastChange, "\r\n")) {
			errJSON(w, 400, "bad_request", map[string]any{"field": fmt.Sprintf("projects[%d].last_change", i)})
			return
		}
	}
	old, _ := json.Marshal(s.projects[id])
	nw, _ := json.Marshal(ps)
	s.projects[id] = ps
	if string(old) == string(nw) {
		writeJSON(w, 200, api.ProjectsResp{Outcome: "unchanged"})
		return
	}
	writeJSON(w, 200, api.ProjectsResp{Outcome: "changed"})
}

// claimHeld answers 409 claim_held unless this computer holds folder id (caller holds s.mu).
func (s *Server) claimHeld(w http.ResponseWriter, id string) bool {
	if c := s.claims[id]; c == nil || c.holder != "this" {
		h := ""
		if c != nil {
			h = c.holder
		}
		errJSON(w, 409, "claim_held", map[string]any{"holder": h, "stale": false})
		return true
	}
	return false
}

// changes is GET /v1/changes: { head_version, documents_changed_at } and nothing else.
func (s *Server) changes(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("folder_id")
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.claimHeld(w, id) {
		return
	}
	resp := api.ChangesResp{}
	if h := s.head(); h.id != "" {
		resp.HeadVersion = sp(h.id)
	}
	if s.docsChangedAt != nil {
		resp.DocumentsChangedAt = sp(s.docsChangedAt.UTC().Format(time.RFC3339))
	}
	writeJSON(w, 200, resp)
}

// healthPost is POST /v1/health: a strict body with exactly one of unlinked, agent: "off" or
// conditions, the server's size limits, and the holder check. Exempt from the Pro gate.
func (s *Server) tokenOK(t string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t == s.Token && t != "" {
		return true
	}
	for _, o := range s.OldTokens {
		if t == o && t != "" {
			return true
		}
	}
	return false
}

func (s *Server) healthPost(w http.ResponseWriter, raw []byte, token string) {
	var in struct {
		FolderID   string          `json:"folder_id"`
		Unlinked   *bool           `json:"unlinked"`
		Agent      *string         `json:"agent"`
		Conditions *api.Conditions `json:"conditions"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || in.FolderID == "" {
		errJSON(w, 400, "bad_request", nil)
		return
	}
	n := 0
	for _, set := range []bool{in.Unlinked != nil, in.Agent != nil, in.Conditions != nil} {
		if set {
			n++
		}
	}
	if n != 1 || (in.Unlinked != nil && !*in.Unlinked) || (in.Agent != nil && *in.Agent != "off") || !conditionsValid(in.Conditions) {
		errJSON(w, 400, "bad_request", nil)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.claimHeld(w, in.FolderID) {
		return
	}
	h := api.HealthBody{Unlinked: in.Unlinked != nil, AgentOff: in.Agent != nil, Conditions: in.Conditions}
	s.health[in.FolderID] = append(s.health[in.FolderID], h)
	if h.Unlinked {
		s.events = append(s.events, "health unlinked "+token)
	}
	status := "ok"
	switch {
	case h.Unlinked:
		status = "unlinked"
	case h.AgentOff:
		status = "agent_off"
	}
	writeJSON(w, 200, map[string]any{"status": status})
}

func conditionsValid(c *api.Conditions) bool {
	if c == nil {
		return true
	}
	if b, _ := json.Marshal(c); len(b) > 12000 {
		return false
	}
	paths := func(ps []string, max int) bool {
		if len(ps) > max {
			return false
		}
		for _, p := range ps {
			if utf8.RuneCountInString(p) > 1024 {
				return false
			}
		}
		return true
	}
	for _, h := range []*api.HeldList{c.DeletesHeld, c.DocumentsHeld, c.RemovalsHeld} {
		if h != nil {
			if _, err := time.Parse(time.RFC3339, h.Until); err != nil || !paths(h.Paths, 20) || h.Total < 0 {
				return false
			}
		}
	}
	if c.IcloudSkipped != nil && !paths(c.IcloudSkipped.Paths, 20) {
		return false
	}
	if c.PermissionNeeded != nil && !paths(c.PermissionNeeded.Folders, 5) {
		return false
	}
	if c.SyncPaused != nil && c.SyncPaused.Reason != "recovery" {
		return false
	}
	if c.FolderMissing != nil {
		switch c.FolderMissing.Reason {
		case "missing", "unreadable", "emptied", "mismatch", "offline":
		default:
			return false
		}
	}
	if u := c.UpdateFailed; u != nil {
		switch u.ReasonCode {
		case api.UpdateFailedCrashed, api.UpdateFailedVerify, api.UpdateFailedInstall, api.UpdateFailedNoRelease:
		default:
			return false
		}
		if u.Version == "" || utf8.RuneCountInString(u.Reason) > 200 {
			return false
		}
	}
	if u := c.UpdateAvailable; u != nil && !strictSemver.MatchString(u.Version) {
		return false
	}
	return true
}

// strictSemver is the server's update_available.version check.
var strictSemver = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
