// Package exec carries out a classify.Plan: batched uploads, downloads, conflict copies and
// local deletes. Every change to an existing local file goes through replaceLocal, which
// re-checks the file and puts the old bytes in the trash first.
package exec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/classify"
	"github.com/aiblewmymind/bridget-cli/internal/fsutil"
	"github.com/aiblewmymind/bridget-cli/internal/hash"
	"github.com/aiblewmymind/bridget-cli/internal/scan"
	"github.com/aiblewmymind/bridget-cli/internal/state"
	"github.com/aiblewmymind/bridget-cli/internal/trash"
)

// ErrPassExpired: the server forgot this pass (404 not_found sync); restart once.
var ErrPassExpired = errors.New("sync pass expired")

// ErrCrash is returned when a test failpoint fires (simulated crash).
var ErrCrash = errors.New("simulated crash")

// ErrClientBug: the server refused something the program must never send (exit 1).
var ErrClientBug = errors.New("internal error: refused request")

type ConflictInfo struct {
	Path, Copy, By string
	Guarded        bool
}

type Deferred struct {
	Path, Reason string
}

type Result struct {
	Uploaded, Downloaded, Merged, Deleted, LocalDeleted int
	Conflicts                                           []ConflictInfo
	Deferred                                            []Deferred
	NotSynced                                           []classify.Skipped
	Readded, BroughtBack                                []string
	ReadOnly                                            bool
	Partial                                             bool
	Retry                                               bool // 503 retry: helper wrote nothing; exit 5
	Unavailable                                         bool
	Busy                                                bool
	Disabled                                            bool
	RateLimited                                         bool
	MassDelete                                          *classify.Confirm
	Recovery                                            bool // bad_base on an upload
	SignedOut                                           bool
	UpdateRequired                                      string
}

// Env is everything one execution needs.
type Env struct {
	Client    *api.Client
	Root      string
	SyncID    string
	Plan      classify.Plan
	State     *state.State
	Scan      scan.Scan
	Bin       *trash.Bin
	Deadline  time.Time // zero = none (hook mode sets 8 s)
	Label     string
	Limits    api.Limits
	Attr      scan.AttrReader
	SaveState func() error
	// Fail is a test failpoint: returning true simulates a crash at that step.
	Fail func(op string) bool
	// MinInterval paces requests (300/min per pass by default).
	MinInterval time.Duration
}

type runner struct {
	Env
	ctx        context.Context
	res        Result
	prev       map[string]state.Entry // entries as they were before this pass
	stop       bool                   // no more writes this pass
	halt       bool                   // no more steps at all (bad base, mass delete, signed out…)
	upBytes    map[string][]byte      // exact local bytes read at upload time
	upBlob     map[string]string
	lastCall   time.Time
	calls      int
	unreadable map[string]string // path → blob of a server copy that isn't text
}

// Run executes the plan.
func Run(ctx context.Context, env Env) (Result, error) {
	if env.Attr == nil {
		env.Attr = scan.DefaultAttr{}
	}
	if env.Limits.CommitMaxFiles == 0 {
		env.Limits = api.DefaultLimits
	}
	if env.SaveState == nil {
		env.SaveState = func() error { return nil }
	}
	if env.MinInterval == 0 {
		env.MinInterval = 200 * time.Millisecond
	}
	r := &runner{Env: env, ctx: ctx, prev: map[string]state.Entry{}, upBytes: map[string][]byte{}, upBlob: map[string]string{}, unreadable: map[string]string{}}
	for k, v := range env.State.Files {
		r.prev[k] = v
	}
	if env.State.Files == nil {
		env.State.Files = map[string]state.Entry{}
	}
	err := r.run()
	return r.res, err
}

func (r *runner) fail(op string) error {
	if r.Fail != nil && r.Fail(op) {
		return ErrCrash
	}
	return nil
}

func (r *runner) late() bool {
	if !r.Deadline.IsZero() && time.Now().After(r.Deadline) {
		r.res.Partial = true
		return true
	}
	return r.ctx.Err() != nil
}

// pace keeps the pass under 300 requests a minute (a burst of 60, then MinInterval apart).
func (r *runner) pace() {
	r.calls++
	if r.calls <= 60 {
		return
	}
	if wait := r.MinInterval - time.Since(r.lastCall); wait > 0 {
		time.Sleep(wait)
	}
	r.lastCall = time.Now()
}

func (r *runner) defer_(p, reason string) {
	r.res.Deferred = append(r.res.Deferred, Deferred{p, reason})
}

func (r *runner) abs(p string) string { return filepath.Join(r.Root, filepath.FromSlash(p)) }

// apiStop maps an error from a write call; returns the error to bubble up (or nil).
func (r *runner) apiStop(err error) error {
	switch {
	case api.IsNotFound(err, "sync"):
		return ErrPassExpired
	case api.IsProRequired(err):
		r.res.ReadOnly = true
	case api.IsMayHaveSaved(err):
		r.res.Partial = true
	case api.IsRetry(err):
		r.res.Retry = true
	case api.IsSignedOut(err):
		r.res.SignedOut, r.halt = true, true
	case api.IsDisabled(err):
		r.res.Disabled, r.halt = true, true
	case api.IsBusy(err):
		r.res.Busy = true
	case api.IsRateLimited(err):
		r.res.RateLimited, r.res.Partial = true, true
	default:
		if n, l, ok := api.IsMassDelete(err); ok {
			r.res.MassDelete = &classify.Confirm{Reason: "mass_delete", Deletes: n, Limit: l}
			r.halt = true
		} else if min, ok := api.IsUpdateRequired(err); ok {
			r.res.UpdateRequired = min
			r.halt = true
		} else {
			r.res.Unavailable = true
		}
	}
	r.stop = true
	return nil
}

func (r *runner) run() error {
	p := r.Plan
	// Adopts: content already equal; only state moves.
	for _, a := range p.Adopt {
		r.State.Files[a.Path] = a.Entry
	}
	steps := []func() error{
		r.kindChangeDeletes,
		r.textCommits,
		r.docDeletes,
		r.docUploads,
		r.textDownloads,
		r.docDownloads,
		r.conflictCopies,
		r.resolutions,
		r.localDeletes,
	}
	for _, s := range steps {
		if r.late() || r.halt {
			break
		}
		if err := s(); err != nil {
			return err
		}
	}
	return r.SaveState()
}

// ---------- text commits ----------

func (r *runner) kindChangeDeletes() error {
	var changes []api.Change
	for _, d := range r.Plan.TextDeletes {
		if d.KindChange {
			b := d.BaseCommit
			changes = append(changes, api.Change{Path: d.Path, BaseCommit: &b})
		}
	}
	if len(changes) > 0 {
		if err := r.commitAll(changes); err != nil {
			return err
		}
	}
	for _, d := range r.Plan.DocDeletes {
		if d.KindChange && !r.stop {
			if err := r.docDelete(d); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *runner) textCommits() error {
	if r.stop || r.res.ReadOnly {
		return nil
	}
	var changes []api.Change
	for _, u := range r.Plan.TextUploads {
		lf, ok := r.Scan.Files[u.Path]
		if !ok || r.Scan.InSkipSet(u.Path) {
			continue
		}
		b, err := os.ReadFile(r.abs(u.Path))
		if err != nil || hash.BlobOID(b) != lf.BlobOID {
			r.defer_(u.Path, "changed_since_scan")
			continue
		}
		send := b
		if pe, ok := r.prev[u.Path]; ok && (pe.EOL == "lf" || pe.EOL == "crlf") && hash.EOLStyle(b) != pe.EOL {
			send = hash.ToEOL(b, pe.EOL)
		}
		r.upBytes[u.Path] = b
		r.upBlob[u.Path] = lf.BlobOID
		t := string(send)
		changes = append(changes, api.Change{Path: u.Path, Text: &t, BaseCommit: u.BaseCommit})
		if u.Readded {
			r.res.Readded = append(r.res.Readded, u.Path)
		}
	}
	for _, d := range r.Plan.TextDeletes {
		if d.KindChange {
			continue
		}
		b := d.BaseCommit
		changes = append(changes, api.Change{Path: d.Path, BaseCommit: &b})
	}
	if len(changes) == 0 {
		return nil
	}
	return r.commitAll(changes)
}

// commitAll packs changes into batches (≤ commit_max_files, encoded ≤ cap − 64 KiB).
func (r *runner) commitAll(changes []api.Change) error {
	maxBody := r.Limits.CommitMaxBodyBytes - 64*1024
	if maxBody <= 0 {
		maxBody = r.Limits.CommitMaxBodyBytes
	}
	var batch []api.Change
	size := 0
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		b := batch
		batch, size = nil, 0
		return r.commitBatch(b)
	}
	for _, c := range changes {
		one, _ := api.CommitBody(r.SyncID, []api.Change{c})
		n := len(one)
		if n > maxBody {
			r.defer_(c.Path, "too_large_to_send")
			continue
		}
		if len(batch) >= r.Limits.CommitMaxFiles || size+n > maxBody {
			if err := flush(); err != nil {
				return err
			}
			if r.stop || r.late() {
				return nil
			}
		}
		batch = append(batch, c)
		size += n
	}
	return flush()
}

func (r *runner) commitBatch(changes []api.Change) error {
	if r.stop || r.late() {
		return nil
	}
	if err := r.fail("before_commit"); err != nil {
		return err
	}
	r.pace()
	resp, err := r.Client.Commit(r.ctx, r.SyncID, changes)
	if err != nil {
		if api.IsTooLarge(err) && len(changes) > 1 {
			h := len(changes) / 2
			if e := r.commitBatch(changes[:h]); e != nil {
				return e
			}
			return r.commitBatch(changes[h:])
		}
		return r.apiStop(err)
	}
	if err := r.fail("after_commit"); err != nil {
		return err
	}
	ver := ""
	if resp.Version != nil {
		ver = *resp.Version
	}
	// Fetch omitted text in batches, blob-checked.
	omitted := map[string]string{} // path → expected blob
	for _, res := range resp.Results {
		if res.TextOmitted {
			switch {
			case res.Outcome == "merged" && res.BlobOID != nil:
				omitted[res.Path] = *res.BlobOID
			case res.Outcome == "conflict" && res.CurrentBlobOID != nil:
				omitted[res.Path] = *res.CurrentBlobOID
			}
		}
	}
	fetched := r.fetchTexts(omitted, ver)
	for _, res := range resp.Results {
		if err := r.handleResult(res, ver, fetched); err != nil {
			return err
		}
		if r.stop {
			break
		}
	}
	if r.State != nil && ver != "" {
		r.State.HeadVersion = ver
		r.State.HeadGeneration = resp.Generation
	}
	if err := r.SaveState(); err != nil {
		return err
	}
	return nil
}

// fetchTexts gets texts by path via /read (25 a call), falling back to /read-at at ver for a
// path whose head moved; every text is checked against its expected blob.
func (r *runner) fetchTexts(want map[string]string, ver string) map[string]string {
	out := map[string]string{}
	if len(want) == 0 {
		return out
	}
	paths := make([]string, 0, len(want))
	for p := range want {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for i := 0; i < len(paths); i += r.Limits.ReadMaxPaths {
		j := i + r.Limits.ReadMaxPaths
		if j > len(paths) {
			j = len(paths)
		}
		r.pace()
		rr, err := r.Client.Read(r.ctx, paths[i:j])
		if err != nil {
			continue
		}
		for _, it := range rr.Items {
			if it.Kind == "file" && it.Text != nil && hash.BlobOID([]byte(*it.Text)) == want[it.Path] {
				out[it.Path] = *it.Text
			}
			if it.Kind == "unreadable" {
				r.unreadable[it.Path] = it.BlobOID
			}
		}
	}
	for _, p := range paths {
		if _, ok := out[p]; ok || ver == "" {
			continue
		}
		r.pace()
		ra, err := r.Client.ReadAt(r.ctx, p, ver)
		if err == nil && ra.Kind == "file" && ra.Text != nil && hash.BlobOID([]byte(*ra.Text)) == want[p] {
			out[p] = *ra.Text
		}
	}
	return out
}

func (r *runner) entryFromBytes(p string, b []byte, base, baseCommit string, eol string) state.Entry {
	e := state.Entry{Source: state.SourceGit, Base: base, BaseCommit: baseCommit, LocalHash: hash.BlobOID(b), NormHash: hash.NormText(b), EOL: eol}
	if fi, err := os.Lstat(r.abs(p)); err == nil {
		e.Size, e.MtimeNs = fi.Size(), fi.ModTime().UnixNano()
	}
	return e
}

func (r *runner) handleResult(res api.CommitResult, ver string, fetched map[string]string) error {
	p := res.Path
	local, uploaded := r.upBytes[p]
	switch res.Outcome {
	case "saved", "unchanged":
		if res.BlobOID == nil {
			delete(r.State.Files, p)
			return nil
		}
		if !uploaded {
			return nil
		}
		eol := hash.EOLStyle(local)
		if pe, ok := r.prev[p]; ok && (pe.EOL == "lf" || pe.EOL == "crlf") {
			eol = pe.EOL
		}
		r.State.Files[p] = r.entryFromBytes(p, local, *res.BlobOID, ver, eol)
		if res.Outcome == "saved" {
			r.res.Uploaded++
		}
	case "merged":
		var text string
		switch {
		case res.Text != nil:
			text = *res.Text
		default:
			t, ok := fetched[p]
			if !ok {
				r.defer_(p, "merge_text_unavailable")
				return nil
			}
			text = t
		}
		if res.BlobOID == nil || hash.BlobOID([]byte(text)) != *res.BlobOID {
			r.defer_(p, "merge_text_mismatch")
			return nil
		}
		// merged exception: only when the local bytes still equal those read at upload.
		err := r.replaceLocal(p, []byte(text), refExact(local), false)
		if err != nil {
			if errors.Is(err, ErrCrash) {
				return err
			}
			return nil // kept; entry keeps its pre-merge base so the next pass merges again
		}
		r.State.Files[p] = r.entryFromBytes(p, []byte(text), *res.BlobOID, ver, hash.EOLStyle([]byte(text)))
		r.res.Merged++
	case "deleted":
		delete(r.State.Files, p)
		r.res.Deleted++
	case "conflict":
		return r.handleConflict(res, ver, fetched, uploaded, local)
	case "refused":
		switch res.Reason {
		case "path", "not_text":
			reason := "name_refused"
			if res.Reason == "not_text" {
				reason = "server_not_text"
			}
			e := r.State.Files[p]
			if lf, ok := r.Scan.Files[p]; ok {
				e.Unsynced = &state.Unsynced{Reason: reason, LocalHash: lf.BlobOID}
				if e.Source == "" {
					e.Source = state.SourceGit
				}
				r.State.Files[p] = e
			}
			r.res.NotSynced = append(r.res.NotSynced, classify.Skipped{Path: p, Reason: reason})
		case "bad_base":
			if !uploaded {
				return ErrClientBug // a delete with a bad base is our bug, not recovery
			}
			// The server's history no longer holds this computer's bases: stop before any
			// download or delete; the pass re-runs as a recovery pass.
			r.State.Recovery = true
			r.res.Recovery = true
			r.stop, r.halt = true, true
		default:
			r.res.NotSynced = append(r.res.NotSynced, classify.Skipped{Path: p, Reason: res.Reason})
		}
	}
	return nil
}

func (r *runner) handleConflict(res api.CommitResult, ver string, fetched map[string]string, uploaded bool, local []byte) error {
	p := res.Path
	by := ""
	if res.LastAuthor != nil {
		by = *res.LastAuthor
	}
	// The only "absent on the server" signal.
	if res.CurrentBlobOID == nil {
		if uploaded {
			// delete_modify: the server deleted it; local changes re-add it next pass (C10).
			delete(r.State.Files, p)
			r.res.Readded = append(r.res.Readded, p)
		}
		return nil
	}
	var current *string
	if res.Current != nil {
		current = res.Current
	} else if res.TextOmitted {
		if t, ok := fetched[p]; ok {
			current = &t
		} else {
			r.defer_(p, "conflict_text_unavailable")
			return nil
		}
	}
	if current == nil {
		// Present on the server but not text or too large: keep local, no copy, never delete.
		if lf, ok := r.Scan.Files[p]; ok {
			e := r.State.Files[p]
			e.Unsynced = &state.Unsynced{Reason: "server_not_text", LocalHash: lf.BlobOID}
			r.State.Files[p] = e
		}
		r.res.NotSynced = append(r.res.NotSynced, classify.Skipped{Path: p, Reason: "server_not_text"})
		return nil
	}
	cur := []byte(*current)
	if !uploaded {
		// A delete answered with a conflict: the server has a version this computer should
		// have — bring it back to the original path (never a copy).
		if err := r.writeNew(p, cur); err != nil {
			if errors.Is(err, ErrCrash) {
				return err
			}
			return nil
		}
		r.State.Files[p] = r.entryFromBytes(p, cur, *res.CurrentBlobOID, ver, hash.EOLStyle(cur))
		r.res.BroughtBack = append(r.res.BroughtBack, p)
		return nil
	}
	if res.Reason == "guarded_field" {
		// The server's task status wins; this computer's text goes to the copy.
		cp, err := r.writeCopy(p, local, by)
		if err != nil {
			if errors.Is(err, ErrCrash) {
				return err
			}
			return nil
		}
		if err := r.replaceLocal(p, cur, refExact(local), false); err != nil {
			if errors.Is(err, ErrCrash) {
				return err
			}
			return nil
		}
		e := r.entryFromBytes(p, cur, *res.CurrentBlobOID, ver, hash.EOLStyle(cur))
		e.Conflict = &state.Conflict{CopyPath: cp, ServerBase: *res.CurrentBlobOID, ServerBaseCommit: ver, CopyHash: hash.BlobOID(local), Guarded: true}
		r.State.Files[p] = e
		r.res.Conflicts = append(r.res.Conflicts, ConflictInfo{Path: p, Copy: cp, By: by, Guarded: true})
		return nil
	}
	cp, err := r.writeCopy(p, cur, by)
	if err != nil {
		if errors.Is(err, ErrCrash) {
			return err
		}
		return nil
	}
	e := r.State.Files[p]
	if e.Source == "" {
		e.Source = state.SourceGit
	}
	e.Conflict = &state.Conflict{CopyPath: cp, ServerBase: *res.CurrentBlobOID, ServerBaseCommit: ver, CopyHash: hash.BlobOID(cur)}
	r.State.Files[p] = e
	r.res.Conflicts = append(r.res.Conflicts, ConflictInfo{Path: p, Copy: cp, By: by})
	return nil
}

// ---------- documents ----------

func (r *runner) docDeletes() error {
	for _, d := range r.Plan.DocDeletes {
		if r.stop || r.res.ReadOnly || r.late() {
			return nil
		}
		if d.KindChange {
			continue
		}
		if err := r.docDelete(d); err != nil {
			return err
		}
	}
	return nil
}

func (r *runner) docDelete(d classify.DocDelete) error {
	r.pace()
	resp, err := r.Client.DeleteDocument(r.ctx, r.SyncID, d.Path, d.BaseVersion)
	if err != nil {
		return r.apiStop(err)
	}
	switch resp.Outcome {
	case "deleted":
		delete(r.State.Files, d.Path)
		r.res.Deleted++
	case "not_found":
		delete(r.State.Files, d.Path)
	}
	return r.SaveState()
}

func (r *runner) docUploads() error {
	for _, u := range r.Plan.DocUploads {
		if r.stop || r.res.ReadOnly || r.late() {
			return nil
		}
		if err := r.docUpload(u, true); err != nil {
			return err
		}
	}
	return nil
}

func (r *runner) docUpload(u classify.DocUpload, retry bool) error {
	lf, ok := r.Scan.Files[u.Path]
	if !ok || r.Scan.InSkipSet(u.Path) {
		return nil
	}
	b, err := os.ReadFile(r.abs(u.Path))
	if err != nil || hash.SHA256Bytes(b) != lf.SHA256 {
		r.defer_(u.Path, "changed_since_scan")
		return nil
	}
	r.pace()
	rs, err := r.Client.Reserve(r.ctx, u.Path, scan.MimeFor(u.Path), int64(len(b)))
	if err != nil {
		switch {
		case api.IsKindClash(err):
			r.res.NotSynced = append(r.res.NotSynced, classify.Skipped{Path: u.Path, Reason: "kind_clash"})
			return nil
		case api.IsTooLarge(err):
			r.res.NotSynced = append(r.res.NotSynced, classify.Skipped{Path: u.Path, Reason: "too_large"})
			return nil
		}
		return r.apiStop(err)
	}
	if err := r.Client.PutUpload(r.ctx, rs.UploadURL, scan.MimeFor(u.Path), rs.UploadHeaders, bytes.NewReader(b), int64(len(b))); err != nil {
		r.defer_(u.Path, "upload_failed")
		return nil
	}
	r.pace()
	fr, err := r.Client.Finalize(r.ctx, rs.UploadID, u.BaseVersion)
	if err != nil {
		return r.apiStop(err)
	}
	switch fr.Outcome {
	case "saved":
		e := state.Entry{Source: state.SourceDoc, Base: fr.Version, LocalHash: lf.SHA256, Size: lf.Size, MtimeNs: lf.MtimeNs}
		if fi, err := os.Lstat(r.abs(u.Path)); err == nil {
			e.Size, e.MtimeNs = fi.Size(), fi.ModTime().UnixNano()
		}
		r.State.Files[u.Path] = e
		r.res.Uploaded++
	case "conflict":
		data, ok := r.fetchDoc(u.Path, nil)
		if ok {
			cp, err := r.writeCopy(u.Path, data, "another AI")
			if err == nil {
				e := r.State.Files[u.Path]
				e.Source = state.SourceDoc
				e.Conflict = &state.Conflict{CopyPath: cp, ServerBase: fr.CurrentVersion, CopyHash: hash.SHA256Bytes(data)}
				r.State.Files[u.Path] = e
				r.res.Conflicts = append(r.res.Conflicts, ConflictInfo{Path: u.Path, Copy: cp, By: "another AI"})
			} else if errors.Is(err, ErrCrash) {
				return err
			}
		}
	case "expired", "not_uploaded":
		if retry {
			return r.docUpload(u, false)
		}
		r.defer_(u.Path, "upload_expired")
	case "refused":
		r.res.NotSynced = append(r.res.NotSynced, classify.Skipped{Path: u.Path, Reason: fr.Reason})
	}
	return r.SaveState()
}

// fetchDoc downloads one document's current bytes (sha256-checked when known).
func (r *runner) fetchDoc(p string, wantSHA *string) ([]byte, bool) {
	items := r.downloadURLs([]string{p})
	it, ok := items[p]
	if !ok || it.Missing {
		return nil, false
	}
	data, err := r.Client.Fetch(r.ctx, it.URL, r.Limits.DocumentMaxBytes)
	if err != nil {
		items = r.downloadURLs([]string{p})
		if it, ok = items[p]; !ok {
			return nil, false
		}
		if data, err = r.Client.Fetch(r.ctx, it.URL, r.Limits.DocumentMaxBytes); err != nil {
			return nil, false
		}
	}
	if it.SHA256 != nil && hash.SHA256Bytes(data) != *it.SHA256 {
		return nil, false
	}
	return data, true
}

func (r *runner) downloadURLs(paths []string) map[string]api.DownloadItem {
	out := map[string]api.DownloadItem{}
	for i := 0; i < len(paths); i += r.Limits.DownloadMaxPaths {
		j := i + r.Limits.DownloadMaxPaths
		if j > len(paths) {
			j = len(paths)
		}
		r.pace()
		resp, err := r.Client.Download(r.ctx, paths[i:j])
		if err != nil {
			continue
		}
		for _, it := range resp.Items {
			out[it.Path] = it
		}
	}
	return out
}

// ---------- downloads ----------

func (r *runner) textDownloads() error {
	var paths []string
	plan := map[string]classify.Download{}
	for _, d := range r.Plan.Downloads {
		if d.Source == state.SourceGit {
			paths = append(paths, d.Path)
			plan[d.Path] = d
		}
	}
	for i := 0; i < len(paths); i += r.Limits.ReadMaxPaths {
		if r.late() {
			return nil
		}
		j := i + r.Limits.ReadMaxPaths
		if j > len(paths) {
			j = len(paths)
		}
		r.pace()
		rr, err := r.Client.Read(r.ctx, paths[i:j])
		if err != nil {
			if e := r.readErr(err); e != nil {
				return e
			}
			return nil
		}
		for _, it := range rr.Items {
			if err := r.applyTextDownload(plan[it.Path], it, rr.Version); err != nil {
				return err
			}
		}
		if err := r.SaveState(); err != nil {
			return err
		}
	}
	return nil
}

func (r *runner) readErr(err error) error {
	switch {
	case api.IsSignedOut(err):
		r.res.SignedOut = true
	case api.IsDisabled(err):
		r.res.Disabled = true
	default:
		r.res.Unavailable = true
	}
	r.res.Partial = true
	return nil
}

func (r *runner) applyTextDownload(d classify.Download, it api.ReadItem, ver string) error {
	p := it.Path
	switch it.Kind {
	case "missing":
		return nil // server-absent next pass; nothing written
	case "unreadable":
		e := r.State.Files[p]
		e.Source = state.SourceGit
		e.Base = it.BlobOID
		e.Unsynced = &state.Unsynced{Reason: "server_not_text"}
		r.State.Files[p] = e
		r.res.NotSynced = append(r.res.NotSynced, classify.Skipped{Path: p, Reason: "server_not_text"})
		return nil
	}
	if it.Text == nil {
		return nil
	}
	b := []byte(*it.Text)
	if hash.BlobOID(b) != it.BlobOID {
		r.defer_(p, "download_mismatch")
		return nil
	}
	var err error
	if d.Over || fsutil.Exists(r.abs(p)) {
		ref := r.refBase(p)
		if d.Owned {
			ref = refScanned(r.Scan.Files[p])
		}
		err = r.replaceLocal(p, b, ref, false)
		if errors.Is(err, errNotBase) {
			// The local file changed since its base: keep it, the incoming version goes to a copy.
			cp, cerr := r.writeCopy(p, b, r.lastAuthor(it))
			if cerr == nil {
				e := r.State.Files[p]
				if e.Source == "" {
					e.Source = state.SourceGit
				}
				e.Conflict = &state.Conflict{CopyPath: cp, ServerBase: it.BlobOID, ServerBaseCommit: ver, CopyHash: it.BlobOID}
				r.State.Files[p] = e
				r.res.Conflicts = append(r.res.Conflicts, ConflictInfo{Path: p, Copy: cp, By: r.lastAuthor(it)})
			} else if errors.Is(cerr, ErrCrash) {
				return cerr
			}
			return nil
		}
	} else {
		err = r.writeNew(p, b)
		if errors.Is(err, fsutil.ErrExists) {
			// A file appeared at the path while downloading: keep it; incoming to a copy.
			return r.incomingToCopy(p, b, it.BlobOID, ver, r.lastAuthor(it))
		}
	}
	if err != nil {
		if errors.Is(err, ErrCrash) {
			return err
		}
		return nil
	}
	// The written bytes must hash to the server's blob. A mismatch means another program wrote
	// the file just now: leave its bytes alone and record nothing, so the next pass sees a
	// local change.
	if got, rerr := os.ReadFile(r.abs(p)); rerr != nil || hash.BlobOID(got) != it.BlobOID {
		r.defer_(p, "concurrent_write")
		return nil
	}
	r.State.Files[p] = r.entryFromBytes(p, b, it.BlobOID, ver, hash.EOLStyle(b))
	r.res.Downloaded++
	return nil
}

func (r *runner) lastAuthor(it api.ReadItem) string {
	if it.LastAuthor != "" {
		return it.LastAuthor
	}
	return "another AI"
}

// incomingToCopy writes a server text version to a conflict copy beside a local file that must
// be kept, and records the conflict.
func (r *runner) incomingToCopy(p string, b []byte, blob, ver, by string) error {
	cp, err := r.writeCopy(p, b, by)
	if err != nil {
		if errors.Is(err, ErrCrash) {
			return err
		}
		return nil
	}
	e := r.State.Files[p]
	if e.Source == "" {
		e.Source = state.SourceGit
	}
	e.Conflict = &state.Conflict{CopyPath: cp, ServerBase: blob, ServerBaseCommit: ver, CopyHash: blob}
	r.State.Files[p] = e
	r.res.Conflicts = append(r.res.Conflicts, ConflictInfo{Path: p, Copy: cp, By: by})
	return nil
}

func (r *runner) docDownloads() error {
	var paths []string
	plan := map[string]classify.Download{}
	for _, d := range r.Plan.Downloads {
		if d.Source == state.SourceDoc {
			paths = append(paths, d.Path)
			plan[d.Path] = d
		}
	}
	if len(paths) == 0 || r.late() {
		return nil
	}
	items := r.downloadURLs(paths)
	refetched := false
	for _, p := range paths {
		if r.late() {
			return nil
		}
		d := plan[p]
		it, ok := items[p]
		if !ok || it.Missing {
			continue
		}
		data, err := r.Client.Fetch(r.ctx, it.URL, r.Limits.DocumentMaxBytes)
		if err != nil && !refetched {
			refetched = true
			items = r.downloadURLs(paths)
			if it, ok = items[p]; !ok {
				continue
			}
			data, err = r.Client.Fetch(r.ctx, it.URL, r.Limits.DocumentMaxBytes)
		}
		if err != nil {
			r.defer_(p, "download_failed")
			continue
		}
		sum := hash.SHA256Bytes(data)
		if it.SHA256 != nil && sum != *it.SHA256 {
			r.defer_(p, "download_mismatch")
			continue
		}
		if d.CompareOnly {
			lf := r.Scan.Files[p]
			if sum == lf.SHA256 {
				r.State.Files[p] = state.Entry{Source: state.SourceDoc, Base: it.Version, LocalHash: sum, Size: lf.Size, MtimeNs: lf.MtimeNs}
				continue
			}
			cp, err := r.writeCopy(p, data, "another AI")
			if err != nil {
				if errors.Is(err, ErrCrash) {
					return err
				}
				continue
			}
			e := r.State.Files[p]
			e.Source = state.SourceDoc
			e.Conflict = &state.Conflict{CopyPath: cp, ServerBase: it.Version, CopyHash: sum}
			r.State.Files[p] = e
			r.res.Conflicts = append(r.res.Conflicts, ConflictInfo{Path: p, Copy: cp, By: "another AI"})
			continue
		}
		if d.Over || fsutil.Exists(r.abs(p)) {
			err = r.replaceLocal(p, data, r.refBase(p), false)
		} else {
			err = r.writeNew(p, data)
		}
		if err != nil {
			if errors.Is(err, ErrCrash) {
				return err
			}
			continue
		}
		e := state.Entry{Source: state.SourceDoc, Base: it.Version, LocalHash: sum}
		if fi, err := os.Lstat(r.abs(p)); err == nil {
			e.Size, e.MtimeNs = fi.Size(), fi.ModTime().UnixNano()
		}
		r.State.Files[p] = e
		r.res.Downloaded++
		if err := r.SaveState(); err != nil {
			return err
		}
	}
	return nil
}

// ---------- conflict copies and resolutions ----------

func (r *runner) conflictCopies() error {
	var texts []string
	for _, c := range r.Plan.ConflictCopies {
		if c.Source == state.SourceGit {
			texts = append(texts, c.Path)
		}
	}
	want := map[string]string{}
	for _, c := range r.Plan.ConflictCopies {
		if c.Source == state.SourceGit {
			want[c.Path] = c.ServerBlob
		}
	}
	got := r.fetchTexts(want, "")
	ver := r.Plan.HeadVersion
	for _, c := range r.Plan.ConflictCopies {
		if r.late() {
			return nil
		}
		var data []byte
		var id string
		if c.Source == state.SourceGit {
			t, ok := got[c.Path]
			if !ok {
				if blob, bad := r.unreadable[c.Path]; bad {
					// The server copy isn't text: keep local, no copy, never delete; listed.
					e := r.State.Files[c.Path]
					e.Source, e.Base = state.SourceGit, blob
					if lf, ok := r.Scan.Files[c.Path]; ok {
						e.Unsynced = &state.Unsynced{Reason: "server_not_text", LocalHash: lf.BlobOID}
					}
					r.State.Files[c.Path] = e
					r.res.NotSynced = append(r.res.NotSynced, classify.Skipped{Path: c.Path, Reason: "server_not_text"})
				}
				continue
			}
			data, id = []byte(t), c.ServerBlob
		} else {
			b, ok := r.fetchDoc(c.Path, nil)
			if !ok {
				continue
			}
			data, id = b, c.Version
		}
		cp, err := r.writeCopy(c.Path, data, "your shared context")
		if err != nil {
			if errors.Is(err, ErrCrash) {
				return err
			}
			continue
		}
		e := state.Entry{Source: c.Source}
		if lf, ok := r.Scan.Files[c.Path]; ok {
			e.LocalHash, e.NormHash, e.EOL, e.Size, e.MtimeNs = localHashOf(lf), lf.NormHash, lf.EOL, lf.Size, lf.MtimeNs
		}
		ch := hash.BlobOID(data)
		if c.Source == state.SourceDoc {
			ch = hash.SHA256Bytes(data)
		}
		e.Conflict = &state.Conflict{CopyPath: cp, ServerBase: id, ServerBaseCommit: ver, CopyHash: ch}
		r.State.Files[c.Path] = e
		r.res.Conflicts = append(r.res.Conflicts, ConflictInfo{Path: c.Path, Copy: cp, By: "your shared context"})
	}
	return r.SaveState()
}

func localHashOf(lf scan.LocalFile) string {
	if lf.Kind == scan.KindDoc {
		return lf.SHA256
	}
	return lf.BlobOID
}

func (r *runner) resolutions() error {
	for _, res := range r.Plan.Resolve {
		if r.late() {
			return nil
		}
		pe := r.prev[res.Path]
		cf := pe.Conflict
		switch res.Kind {
		case "forget":
			delete(r.State.Files, res.Path)
		case "clear_flag":
			if e, ok := r.State.Files[res.Path]; ok {
				e.Conflict = nil
				r.State.Files[res.Path] = e
			}
		case "clear_conflict", "drop_copy":
			if cf != nil {
				if err := r.replaceLocal(cf.CopyPath, nil, refHash(cf.CopyHash, pe.Source), true); err != nil && errors.Is(err, ErrCrash) {
					return err
				}
			}
			if e, ok := r.State.Files[res.Path]; ok {
				e.Conflict = nil
				r.State.Files[res.Path] = e
			}
		case "keep_copy":
			// The copy becomes the original: a safety copy first, then a
			// no-replace move onto the free original path. The entry's base is the server version
			// the copy was written from and its local hash is that version's (never the current
			// bytes), so an edited copy is a local change the next pass uploads.
			if cf == nil {
				continue
			}
			if err := r.adoptCopy(res.Path, pe, cf); err != nil && errors.Is(err, ErrCrash) {
				return err
			}
		case "refresh_copy":
			if cf == nil {
				continue
			}
			var data []byte
			var id, commit string
			if pe.Source == state.SourceDoc {
				items := r.downloadURLs([]string{res.Path})
				it, ok := items[res.Path]
				if !ok || it.Missing {
					continue
				}
				b, err := r.Client.Fetch(r.ctx, it.URL, r.Limits.DocumentMaxBytes)
				if err != nil || (it.SHA256 != nil && hash.SHA256Bytes(b) != *it.SHA256) {
					continue
				}
				data, id = b, it.Version
			} else {
				r.pace()
				rr, err := r.Client.Read(r.ctx, []string{res.Path})
				if err != nil || len(rr.Items) != 1 || rr.Items[0].Kind != "file" || rr.Items[0].Text == nil {
					continue
				}
				data, id, commit = []byte(*rr.Items[0].Text), rr.Items[0].BlobOID, rr.Version
			}
			if err := r.replaceLocal(cf.CopyPath, data, refHash(cf.CopyHash, pe.Source), false); err != nil {
				if errors.Is(err, ErrCrash) {
					return err
				}
				continue // the user edited the copy: leave it
			}
			e := r.State.Files[res.Path]
			c2 := *cf
			c2.ServerBase, c2.ServerBaseCommit = id, commit
			if pe.Source == state.SourceDoc {
				c2.CopyHash = hash.SHA256Bytes(data)
			} else {
				c2.CopyHash = hash.BlobOID(data)
			}
			e.Conflict = &c2
			r.State.Files[res.Path] = e
		}
	}
	return r.SaveState()
}

func (r *runner) localDeletes() error {
	for _, p := range r.Plan.LocalDeletes {
		if r.late() {
			return nil
		}
		if err := r.replaceLocal(p, nil, r.refBase(p), true); err != nil {
			if errors.Is(err, ErrCrash) {
				return err
			}
			continue
		}
		delete(r.State.Files, p)
		r.res.LocalDeleted++
	}
	return r.SaveState()
}

// ---------- safe writes ----------

var errNotBase = errors.New("local file changed since its base")

// ref says what the current local bytes must be for an overwrite or delete to proceed.
type ref struct {
	exact []byte // the exact bytes read at upload time (merged, guarded_field)
	blob  string // blob id (text) to match
	norm  string // EOL-normalised hash to match (text base)
	sha   string // sha256 to match (documents)
}

func refExact(b []byte) ref { return ref{exact: b} }

func refHash(h string, src state.Source) ref {
	if src == state.SourceDoc {
		return ref{sha: h}
	}
	return ref{blob: h}
}

func refScanned(lf scan.LocalFile) ref {
	if lf.Kind == scan.KindDoc {
		return ref{sha: lf.SHA256}
	}
	return ref{blob: lf.BlobOID}
}

func (r *runner) refBase(p string) ref {
	pe := r.prev[p]
	if pe.Source == state.SourceDoc {
		return ref{sha: pe.LocalHash}
	}
	return ref{blob: pe.Base, norm: pe.NormHash}
}

func (f ref) matches(b []byte) bool {
	switch {
	case f.exact != nil:
		return bytes.Equal(b, f.exact)
	case f.sha != "":
		return hash.SHA256Bytes(b) == f.sha
	default:
		return (f.blob != "" && hash.BlobOID(b) == f.blob) || (f.norm != "" && hash.NormText(b) == f.norm)
	}
}

// replaceLocal is the only way an existing file in the folder is overwritten or deleted.
// newBytes nil with del = delete. It refuses project paths and placeholders, writes and fsyncs
// the new bytes to a temp file first, re-checks the file against ref, trashes the old bytes,
// re-checks once more, then renames — so the window for a concurrent edit is microseconds
func (r *runner) replaceLocal(p string, newBytes []byte, f ref, del bool) error {
	if r.Scan.InSkipSet(p) {
		r.defer_(p, "in_project")
		return errors.New("in project")
	}
	abs := r.abs(p)
	fi, err := os.Lstat(abs)
	if errors.Is(err, os.ErrNotExist) {
		if del {
			return nil
		}
		return r.writeNew(p, newBytes)
	}
	if err != nil {
		r.defer_(p, "unreadable")
		return err
	}
	if !scan.Readable(r.Attr, abs, fi) || r.Attr.IsPlaceholder(abs, fi) {
		r.defer_(p, "placeholder")
		return errors.New("placeholder or not a regular file")
	}
	var tmp string
	if !del {
		if err := r.fail("before_write"); err != nil {
			return err
		}
		tmp, err = fsutil.WriteTemp(abs, newBytes, fi.Mode().Perm())
		if err != nil {
			r.defer_(p, "write_failed")
			return err
		}
	}
	drop := func() {
		if tmp != "" {
			_ = os.Remove(tmp)
		}
	}
	cur, err := os.ReadFile(abs)
	if err != nil {
		drop()
		r.defer_(p, "unreadable")
		return err
	}
	if !f.matches(cur) {
		drop()
		r.defer_(p, "changed_since_scan")
		return errNotBase
	}
	if err := r.fail("before_trash"); err != nil {
		drop()
		return err
	}
	if r.Bin == nil {
		drop()
		r.defer_(p, "trash_failed")
		return errors.New("no trash")
	}
	if del {
		if _, err := r.Bin.Take(r.Root, p); err != nil {
			r.defer_(p, "trash_failed")
			return err
		}
		return r.fail("after_delete")
	}
	if _, err := r.Bin.Keep(r.Root, p); err != nil {
		drop()
		r.defer_(p, "trash_failed")
		return err
	}
	if err := r.fail("before_rename"); err != nil {
		drop()
		return err
	}
	// Last look: a write that landed after the trash copy is kept, never replaced.
	if now, err := os.ReadFile(abs); err != nil || !bytes.Equal(now, cur) {
		drop()
		r.defer_(p, "changed_since_scan")
		return errNotBase
	}
	if err := fsutil.Rename(tmp, abs); err != nil {
		drop()
		r.defer_(p, "write_failed")
		return err
	}
	fsutil.SyncDir(filepath.Dir(abs))
	return r.fail("after_write")
}

// adoptCopy moves a kept conflict copy onto its deleted original.
func (r *runner) adoptCopy(orig string, pe state.Entry, cf *state.Conflict) error {
	if r.Scan.InSkipSet(orig) || r.Scan.InSkipSet(cf.CopyPath) {
		r.defer_(orig, "in_project")
		return errors.New("in project")
	}
	src, dst := r.abs(cf.CopyPath), r.abs(orig)
	fi, err := os.Lstat(src)
	if err != nil || !scan.Readable(r.Attr, src, fi) || r.Attr.IsPlaceholder(src, fi) {
		r.defer_(cf.CopyPath, "placeholder")
		return errors.New("copy not movable")
	}
	if fsutil.Exists(dst) {
		r.defer_(orig, "exists_locally")
		return fsutil.ErrExists
	}
	if r.Bin == nil {
		r.defer_(cf.CopyPath, "trash_failed")
		return errors.New("no trash")
	}
	if err := r.fail("before_trash"); err != nil {
		return err
	}
	if _, err := r.Bin.Keep(r.Root, cf.CopyPath); err != nil {
		r.defer_(cf.CopyPath, "trash_failed")
		return err
	}
	if err := r.fail("before_rename"); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := fsutil.RenameNoReplace(src, dst); err != nil {
		r.defer_(orig, "exists_locally")
		return err
	}
	src2 := pe.Source
	if src2 == "" {
		src2 = state.SourceGit
	}
	// Size -1: the next scan always re-hashes the file (no fast path on stale metadata).
	r.State.Files[orig] = state.Entry{Source: src2, Base: cf.ServerBase, BaseCommit: cf.ServerBaseCommit, LocalHash: cf.CopyHash, Size: -1}
	return r.fail("after_write")
}

// writeNew writes a file at a path that must not exist yet: temp file, then a no-replace
// placement, so a file created there meanwhile is never overwritten (fsutil.ErrExists).
func (r *runner) writeNew(p string, b []byte) error {
	if r.Scan.InSkipSet(p) {
		r.defer_(p, "in_project")
		return errors.New("in project")
	}
	abs := r.abs(p)
	if fsutil.Exists(abs) {
		r.defer_(p, "exists_locally")
		return fsutil.ErrExists
	}
	if err := r.fail("before_write"); err != nil {
		return err
	}
	tmp, err := fsutil.WriteTemp(abs, b, 0o644)
	if err != nil {
		r.defer_(p, "write_failed")
		return err
	}
	if err := r.fail("before_rename"); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := fsutil.RenameNoReplace(tmp, abs); err != nil {
		os.Remove(tmp)
		if errors.Is(err, fsutil.ErrExists) {
			r.defer_(p, "exists_locally")
			return fsutil.ErrExists
		}
		r.defer_(p, "write_failed")
		return err
	}
	return r.fail("after_write")
}

// SafeReplace replaces (or creates) root/rel with newBytes outside a sync pass (restore):
// the current bytes must hash to expectBlob (empty = any), and go to the trash first.
func SafeReplace(root string, bin *trash.Bin, rel string, newBytes []byte, expectBlob string) error {
	r := &runner{Env: Env{Root: root, Bin: bin, Attr: scan.DefaultAttr{}}}
	f := ref{blob: expectBlob}
	if expectBlob == "" {
		abs := r.abs(rel)
		if cur, err := os.ReadFile(abs); err == nil {
			f = ref{exact: cur}
		}
	}
	err := r.replaceLocal(rel, newBytes, f, false)
	if err == nil {
		return nil
	}
	if len(r.res.Deferred) > 0 {
		return fmt.Errorf("%s: %s", rel, r.res.Deferred[0].Reason)
	}
	return err
}

// SanitizeLabel keeps letters, digits, space and '-', ≤ 40 characters; default "another AI".
func SanitizeLabel(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= 40 {
			break
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ' || r == '-' {
			b.WriteRune(r)
			n++
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return "another AI"
	}
	return out
}

// CopyName is <stem>.from-<label>.<ext> (no extension: <name>.from-<label>); n > 1 adds -n.
func CopyName(p, label string, n int) string {
	dir, base := path.Split(p)
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" { // dotfile like ".env"
		stem, ext = base, ""
	}
	suffix := ".from-" + SanitizeLabel(label)
	if n > 1 {
		suffix += fmt.Sprintf("-%d", n)
	}
	return dir + stem + suffix + ext
}

// writeCopy writes data to a free conflict-copy name and returns it.
func (r *runner) writeCopy(p string, data []byte, label string) (string, error) {
	for n := 1; n < 1000; n++ {
		cp := CopyName(p, label, n)
		if fsutil.Exists(r.abs(cp)) {
			continue
		}
		if _, tracked := r.State.Files[cp]; tracked {
			continue
		}
		if err := r.writeNew(cp, data); err != nil {
			if errors.Is(err, fsutil.ErrExists) {
				continue
			}
			return "", err
		}
		return cp, nil
	}
	return "", errors.New("no free copy name")
}

var _ fs.FileInfo // keep io/fs imported for AttrReader signatures
