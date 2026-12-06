// Package classify is the pure planner: (previous state, folder scan, server state) → an
// action plan. It never touches the disk or the network.
package classify

import (
	"sort"
	"strings"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/scan"
	"github.com/aiblewmymind/bridget-cli/internal/state"
	"golang.org/x/text/unicode/norm"
)

type Input struct {
	Prev         state.State
	Local        scan.Scan
	Server       api.StateResp
	AcceptLocal  bool
	AllowDeletes bool
	OS           string
	// Frozen: paths a background pass holds. They produce no action and are listed
	// in Plan.Frozen as bg_held. to_local holds are passed only while the local file is
	// unchanged, so an edit re-adds the file through the normal rules.
	Frozen map[string]bool
	// ExpiredLocal: expired to_local holds. Their local deletes don't count toward
	// local_mass_delete.
	ExpiredLocal map[string]bool
}

type TextUpload struct {
	Path       string
	BaseCommit *string
	Replacing  bool // a kind change: the other kind is deleted first
	Readded    bool // the server had deleted it; local changes re-add it
}

type TextDelete struct {
	Path       string
	BaseCommit string
	KindChange bool
}

type DocUpload struct {
	Path        string
	BaseVersion *string
}

type DocDelete struct {
	Path        string
	BaseVersion string
	KindChange  bool
}

type Download struct {
	Path        string
	Source      state.Source
	ServerBlob  string  // text: expected blob id
	Version     string  // doc: server version
	SHA256      *string // doc: expected sha256 (nil = unknown)
	Over        bool    // replaces an existing local file (subject to replaceLocal)
	CompareOnly bool    // doc with unknown sha256: equal → adopt, different → conflict copy
	Owned       bool    // server_owned path: local edits are replaced
}

type Adopt struct {
	Path  string
	Entry state.Entry
}

type ConflictCopy struct {
	Path       string
	Source     state.Source
	ServerBlob string
	Version    string
}

// Resolution kinds: refresh_copy | keep_local | keep_copy | clear_conflict | drop_copy | forget.
type Resolution struct {
	Path string
	Kind string
}

type Skipped struct {
	Path   string
	Reason string
}

type Confirm struct {
	Reason  string // mass_delete | local_mass_delete | recovery
	Deletes int
	Limit   int
	Held    int
}

type Plan struct {
	TextUploads       []TextUpload
	TextDeletes       []TextDelete
	DocUploads        []DocUpload
	DocDeletes        []DocDelete
	Downloads         []Download
	LocalDeletes      []string
	Adopt             []Adopt
	ConflictCopies    []ConflictCopy
	Resolve           []Resolution
	NotDownloaded     []Skipped // case_clash | windows_name | kind_clash | in_project
	Frozen            []Skipped // local files kept as they are and listed
	Held              []string
	ServerDeleteCount int
	NeedsConfirm      *Confirm
	Recovery          bool
	HeadVersion       string
	HeadGeneration    int64
	Truncated         bool // the server head is truncated: the guard asks for any server delete
}

// Empty reports whether the plan moves nothing.
func (p Plan) Writes() int {
	return len(p.TextUploads) + len(p.TextDeletes) + len(p.DocUploads) + len(p.DocDeletes) + len(p.Downloads) + len(p.LocalDeletes) + len(p.ConflictCopies) + len(p.Resolve)
}

func sp(s string) *string { return &s }

type ctx struct {
	in       Input
	plan     *Plan
	head     string
	st       map[string]api.FileEntry
	sd       map[string]api.DocEntry
	owned    map[string]bool
	held     map[string]bool
	lowerSrv map[string][]string // lower-case → server paths (case-insensitive FS)
	lowerLoc map[string]string
}

// Build makes the plan.
func Build(in Input) Plan {
	p := Plan{HeadGeneration: in.Server.Head.Generation, Truncated: in.Server.Head.Truncated}
	c := &ctx{in: in, plan: &p, st: map[string]api.FileEntry{}, sd: map[string]api.DocEntry{}, owned: map[string]bool{}, held: map[string]bool{}, lowerSrv: map[string][]string{}, lowerLoc: map[string]string{}}
	if in.Server.Head.Version != nil {
		c.head = *in.Server.Head.Version
		p.HeadVersion = c.head
	}
	p.Recovery = in.Prev.Recovery ||
		in.Server.Head.Generation < in.Prev.HeadGeneration ||
		(in.Server.Head.Version == nil && in.Prev.HeadVersion != "")
	for _, f := range in.Server.Files {
		c.st[f.Path] = f
	}
	for _, d := range in.Server.Documents {
		c.sd[d.Path] = d
	}
	for _, o := range in.Server.ServerOwned {
		c.owned[o] = true
	}
	for _, h := range in.Prev.Held {
		c.held[h] = true
	}
	for path := range c.st {
		c.lowerSrv[strings.ToLower(path)] = append(c.lowerSrv[strings.ToLower(path)], path)
	}
	for path := range c.sd {
		c.lowerSrv[strings.ToLower(path)] = append(c.lowerSrv[strings.ToLower(path)], path)
	}
	for k := range c.lowerSrv {
		sort.Strings(c.lowerSrv[k])
	}
	all := map[string]bool{}
	for k, lf := range in.Local.Files {
		if strings.ContainsRune(k, 0) { // a second local spelling of the same key
			p.Frozen = append(p.Frozen, Skipped{lf.Path, "case_clash"})
			continue
		}
		all[k] = true
		c.lowerLoc[strings.ToLower(k)] = k
	}
	for k := range in.Prev.Files {
		all[k] = true
	}
	for k := range c.st {
		all[k] = true
	}
	for k := range c.sd {
		all[k] = true
	}
	paths := make([]string, 0, len(all))
	for k := range all {
		paths = append(paths, k)
	}
	sort.Strings(paths)
	for _, path := range paths {
		c.one(path)
	}
	// Kind-change deletes run first: keep them at the front of their lists.
	sort.SliceStable(p.TextDeletes, func(i, j int) bool { return p.TextDeletes[i].KindChange && !p.TextDeletes[j].KindChange })
	sort.SliceStable(p.DocDeletes, func(i, j int) bool { return p.DocDeletes[i].KindChange && !p.DocDeletes[j].KindChange })
	p.ServerDeleteCount = len(p.TextDeletes) + len(p.DocDeletes)
	limit := in.Server.DeleteGuard.Limit
	if limit <= 0 {
		limit = 1
	}
	switch {
	case !in.AllowDeletes && (p.ServerDeleteCount > limit || (in.Server.Head.Truncated && p.ServerDeleteCount > 0)):
		p.NeedsConfirm = &Confirm{Reason: "mass_delete", Deletes: p.ServerDeleteCount, Limit: limit}
	case !in.AllowDeletes && CountLocalDeletes(p.LocalDeletes, in.ExpiredLocal) > limit:
		p.NeedsConfirm = &Confirm{Reason: "local_mass_delete", Deletes: CountLocalDeletes(p.LocalDeletes, in.ExpiredLocal), Limit: limit}
	case len(p.Held) > 0 && !in.AcceptLocal:
		p.NeedsConfirm = &Confirm{Reason: "recovery", Held: len(p.Held)}
	}
	return p
}

// CountLocalDeletes is the local deletes the local_mass_delete guard counts: all but expired
// to_local holds.
func CountLocalDeletes(dels []string, expired map[string]bool) int {
	n := 0
	for _, d := range dels {
		if !expired[d] {
			n++
		}
	}
	return n
}

func localHash(lf scan.LocalFile) string {
	if lf.Kind == scan.KindDoc {
		return lf.SHA256
	}
	return lf.BlobOID
}

// equalText: local equals the server blob exactly or after CRLF→LF.
func equalText(lf scan.LocalFile, blob string) bool {
	return lf.Kind == scan.KindText && blob != "" && (lf.BlobOID == blob || (lf.LFBlobOID != "" && lf.LFBlobOID == blob))
}

func (c *ctx) adoptText(path string, lf scan.LocalFile, blob string) {
	eol := lf.EOL
	if lf.BlobOID != blob {
		eol = "lf"
	}
	c.plan.Adopt = append(c.plan.Adopt, Adopt{path, state.Entry{Source: state.SourceGit, Base: blob, BaseCommit: c.head, LocalHash: lf.BlobOID, NormHash: lf.NormHash, EOL: eol, Size: lf.Size, MtimeNs: lf.MtimeNs}})
}

func (c *ctx) adoptDoc(path string, lf scan.LocalFile, version string) {
	c.plan.Adopt = append(c.plan.Adopt, Adopt{path, state.Entry{Source: state.SourceDoc, Base: version, LocalHash: lf.SHA256, Size: lf.Size, MtimeNs: lf.MtimeNs}})
}

// downloadable applies the not-downloaded rules (case clash, Windows names, kind clash).
func (c *ctx) downloadable(path string) bool {
	if c.in.Local.CaseInsensitive {
		low := strings.ToLower(path)
		if l, ok := c.lowerLoc[low]; ok && l != path {
			c.plan.NotDownloaded = append(c.plan.NotDownloaded, Skipped{path, "case_clash"})
			return false
		}
		if srv := c.lowerSrv[low]; len(srv) > 1 && srv[0] != path {
			c.plan.NotDownloaded = append(c.plan.NotDownloaded, Skipped{path, "case_clash"})
			return false
		}
	}
	if c.in.OS == "windows" && scan.WindowsNameProblem(path) {
		c.plan.NotDownloaded = append(c.plan.NotDownloaded, Skipped{path, "windows_name"})
		return false
	}
	if n := norm.NFC.String(path); n != path {
		// The server spells it differently from its NFC key: writing it could collide with a
		// local file on normalisation-insensitive filesystems. Refused only when one exists.
		if _, ok := c.in.Local.Files[n]; ok {
			c.plan.NotDownloaded = append(c.plan.NotDownloaded, Skipped{path, "spelling"})
			return false
		}
	}
	return true
}

func (c *ctx) download(path string, src state.Source, over bool) {
	if !c.downloadable(path) {
		return
	}
	d := Download{Path: path, Source: src, Over: over, Owned: c.owned[path]}
	if src == state.SourceGit {
		d.ServerBlob = c.st[path].BlobOID
	} else {
		doc := c.sd[path]
		d.Version, d.SHA256 = doc.Version, doc.SHA256
	}
	c.plan.Downloads = append(c.plan.Downloads, d)
}

func (c *ctx) conflictCopy(path string, src state.Source) {
	if !c.downloadable(path) {
		return
	}
	cc := ConflictCopy{Path: path, Source: src}
	if src == state.SourceGit {
		cc.ServerBlob = c.st[path].BlobOID
	} else {
		cc.Version = c.sd[path].Version
	}
	c.plan.ConflictCopies = append(c.plan.ConflictCopies, cc)
}

func (c *ctx) uploadNew(path string, lf scan.LocalFile, readded bool) {
	if lf.Kind == scan.KindDoc {
		c.plan.DocUploads = append(c.plan.DocUploads, DocUpload{Path: path})
		return
	}
	c.plan.TextUploads = append(c.plan.TextUploads, TextUpload{Path: path, Readded: readded})
}

func (c *ctx) one(path string) {
	in := c.in
	p := c.plan
	lf, hasL := in.Local.Files[path]
	pe, hasP := in.Prev.Files[path]
	st, hasST := c.st[path]
	sdoc, hasSD := c.sd[path]

	// 0a. Code projects: outside the sync entirely; Prev entries kept untouched.
	if in.Local.InSkipSet(path) {
		if hasST || hasSD {
			p.NotDownloaded = append(p.NotDownloaded, Skipped{path, "in_project"})
		}
		return
	}
	// Background holds: no action at all while held.
	if in.Frozen[path] {
		p.Frozen = append(p.Frozen, Skipped{path, "bg_held"})
		return
	}
	// 6. A path held as both a server text file and a server document: document skipped.
	if hasST && hasSD {
		p.NotDownloaded = append(p.NotDownloaded, Skipped{path, "kind_clash"})
		hasSD = false
	}
	// 7. Server-owned: download-only; local edits are replaced.
	if c.owned[path] {
		if hasST {
			if hasL && equalText(lf, st.BlobOID) {
				c.adoptText(path, lf, st.BlobOID)
			} else if !hasL || !lf.Placeholder {
				c.download(path, state.SourceGit, hasL)
			}
		}
		return
	}
	// An untracked, copy-shaped file whose original sits next to it is a conflict copy whose
	// record was lost: never shared. Shared files named like copies sync.
	if hasL && lf.CopyLike && lf.SkipReason == "" && !hasP && !hasST && !hasSD {
		if orig := scan.CopyOriginal(path); orig != "" {
			if _, ok := in.Local.Files[orig]; ok {
				p.Frozen = append(p.Frozen, Skipped{path, "conflict_copy"})
				return
			}
		}
	}
	if hasL && lf.SkipReason == "conflict_copy" {
		// Conflict copies are never shared: kept and listed.
		p.Frozen = append(p.Frozen, Skipped{path, "conflict_copy"})
		return
	}
	// 0. Frozen local files.
	if hasL && hasP && pe.Unsynced != nil && pe.Unsynced.LocalHash == localHash(lf) {
		p.Frozen = append(p.Frozen, Skipped{path, pe.Unsynced.Reason})
		return
	}
	if !hasL && hasP && pe.Unsynced != nil && pe.Unsynced.Reason == "server_not_text" && hasST && st.BlobOID == pe.Base {
		p.Frozen = append(p.Frozen, Skipped{path, "server_not_text"})
		return
	}
	if hasL && lf.Kind == scan.KindSkip {
		p.Frozen = append(p.Frozen, Skipped{path, lf.SkipReason})
		return
	}
	if !hasL && in.Local.IsUnreadable(path) {
		// Under a folder that couldn't be listed: unknown, never deleted or written over.
		if hasST || hasSD || hasP {
			p.Frozen = append(p.Frozen, Skipped{path, "unreadable"})
		}
		return
	}
	if !hasL && in.Local.IsIgnored(path) {
		if hasST || hasSD {
			p.Frozen = append(p.Frozen, Skipped{path, "ignored"})
		}
		return
	}
	// 2a. A task-status copy: the original syncs normally; the copy is kept and listed.
	if hasP && pe.Conflict != nil && pe.Conflict.Guarded {
		if _, ok := in.Local.Files[pe.Conflict.CopyPath]; ok {
			p.Frozen = append(p.Frozen, Skipped{pe.Conflict.CopyPath, "conflict"})
		} else {
			p.Resolve = append(p.Resolve, Resolution{path, "clear_flag"})
		}
		pe.Conflict = nil // decide the original on the normal rules (local copy of the entry only)
	}
	// 2. Conflicted paths.
	if hasP && pe.Conflict != nil {
		if c.conflicted(path, lf, hasL, pe, st, hasST, sdoc, hasSD) {
			return
		}
		pe.Conflict = nil
	}
	// Held from an earlier recovery pass: stays held until --accept-local.
	if c.held[path] && hasL && !hasST && !hasSD && !hasP {
		if in.AcceptLocal {
			c.uploadNew(path, lf, false)
		} else {
			p.Held = append(p.Held, path)
		}
		return
	}
	// 1. Equal content wins first.
	if hasL && hasST && equalText(lf, st.BlobOID) {
		if !(hasP && pe.Source == state.SourceGit && pe.Base == st.BlobOID && pe.LocalHash == lf.BlobOID && pe.Size == lf.Size && pe.MtimeNs == lf.MtimeNs) {
			c.adoptText(path, lf, st.BlobOID)
		}
		return
	}
	if hasL && hasSD && lf.Kind == scan.KindDoc {
		if sdoc.SHA256 != nil && *sdoc.SHA256 == lf.SHA256 {
			if !(hasP && pe.Base == sdoc.Version && pe.LocalHash == lf.SHA256 && pe.Size == lf.Size && pe.MtimeNs == lf.MtimeNs) {
				c.adoptDoc(path, lf, sdoc.Version)
			}
			return
		}
		if sdoc.SHA256 == nil && (!hasP || pe.Base != sdoc.Version) {
			if c.downloadable(path) {
				p.Downloads = append(p.Downloads, Download{Path: path, Source: state.SourceDoc, Version: sdoc.Version, CompareOnly: true, Over: true})
			}
			return
		}
	}
	// 3. Recovery: never delete anything on either side.
	if p.Recovery {
		switch {
		case !hasL && hasST:
			c.download(path, state.SourceGit, false)
		case !hasL && hasSD:
			c.download(path, state.SourceDoc, false)
		case hasL && hasST:
			c.conflictCopy(path, state.SourceGit)
		case hasL && hasSD:
			c.conflictCopy(path, state.SourceDoc)
		case hasL:
			if in.AcceptLocal {
				c.uploadNew(path, lf, false)
			} else {
				p.Held = append(p.Held, path)
			}
		case hasP:
			p.Resolve = append(p.Resolve, Resolution{path, "forget"})
		}
		return
	}
	// 5. Kind changes: old kind deleted (counted) before the new kind uploads.
	if hasP && hasL {
		if pe.Source == state.SourceGit && lf.Kind == scan.KindDoc {
			if hasST {
				p.TextDeletes = append(p.TextDeletes, TextDelete{Path: path, BaseCommit: pe.BaseCommit, KindChange: true})
			}
			p.DocUploads = append(p.DocUploads, DocUpload{Path: path})
			return
		}
		if pe.Source == state.SourceDoc && lf.Kind == scan.KindText {
			if hasSD {
				p.DocDeletes = append(p.DocDeletes, DocDelete{Path: path, BaseVersion: pe.Base, KindChange: true})
			}
			p.TextUploads = append(p.TextUploads, TextUpload{Path: path, Replacing: true})
			return
		}
	}
	src := state.SourceGit
	switch {
	case hasL && lf.Kind == scan.KindDoc, !hasL && hasSD, !hasL && !hasST && hasP && pe.Source == state.SourceDoc:
		src = state.SourceDoc
	}
	hasS := hasST
	if src == state.SourceDoc {
		hasS = hasSD
	}
	// 4 / 9. Normal rows.
	if hasP {
		lc := hasL && localChanged(pe, lf)
		sc := hasS && serverChanged(pe, src, st, sdoc)
		switch {
		case hasL && hasS:
			switch {
			case !lc && !sc:
				if pe.Size != lf.Size || pe.MtimeNs != lf.MtimeNs {
					e := pe
					e.Size, e.MtimeNs = lf.Size, lf.MtimeNs
					p.Adopt = append(p.Adopt, Adopt{path, e})
				}
			case lc && !sc, lc && sc:
				if src == state.SourceDoc {
					p.DocUploads = append(p.DocUploads, DocUpload{Path: path, BaseVersion: sp(pe.Base)})
				} else {
					p.TextUploads = append(p.TextUploads, TextUpload{Path: path, BaseCommit: sp(pe.BaseCommit)})
				}
			case !lc && sc:
				if lf.Placeholder {
					p.Frozen = append(p.Frozen, Skipped{path, "held"})
					return
				}
				c.download(path, src, true)
			}
		case !hasL && hasS:
			if sc {
				c.download(path, src, false) // a server change wins over a local delete
			} else if src == state.SourceDoc {
				p.DocDeletes = append(p.DocDeletes, DocDelete{Path: path, BaseVersion: pe.Base})
			} else {
				p.TextDeletes = append(p.TextDeletes, TextDelete{Path: path, BaseCommit: pe.BaseCommit})
			}
		case hasL && !hasS:
			if lc {
				c.uploadNew(path, lf, true)
			} else if lf.Placeholder {
				p.Frozen = append(p.Frozen, Skipped{path, "held"})
			} else {
				p.LocalDeletes = append(p.LocalDeletes, path)
			}
		default:
			p.Resolve = append(p.Resolve, Resolution{path, "forget"})
		}
		return
	}
	switch {
	case hasL && !hasS:
		c.uploadNew(path, lf, false)
	case hasL && hasS:
		c.conflictCopy(path, src)
	case !hasL && hasS:
		c.download(path, src, false)
	}
}

// serverIDHash is the content hash of the server version (blob id, or sha256 for documents).
func serverIDHash(pe state.Entry, st api.FileEntry, sd api.DocEntry) string {
	if pe.Source == state.SourceDoc {
		if sd.SHA256 != nil {
			return *sd.SHA256
		}
		return ""
	}
	return st.BlobOID
}

// LocalChanged reports whether the local file differs from the bytes last synced.
func LocalChanged(pe state.Entry, lf scan.LocalFile) bool { return localChanged(pe, lf) }

func localChanged(pe state.Entry, lf scan.LocalFile) bool {
	if lf.Kind == scan.KindDoc {
		return pe.LocalHash != lf.SHA256
	}
	if pe.NormHash != "" && lf.NormHash != "" {
		return pe.NormHash != lf.NormHash
	}
	return pe.LocalHash != lf.BlobOID
}

func serverChanged(pe state.Entry, src state.Source, st api.FileEntry, sd api.DocEntry) bool {
	if src == state.SourceDoc {
		return sd.Version != pe.Base
	}
	return st.BlobOID != pe.Base
}

// conflicted applies the conflict state machine. It returns false when the original should be
// decided on the normal rules instead (the user kept the copy and deleted the original).
func (c *ctx) conflicted(path string, lf scan.LocalFile, hasL bool, pe state.Entry, st api.FileEntry, hasST bool, sd api.DocEntry, hasSD bool) bool {
	p := c.plan
	cf := pe.Conflict
	cp, hasCopy := c.in.Local.Files[cf.CopyPath]
	hasS := hasST
	serverID := st.BlobOID
	if pe.Source == state.SourceDoc {
		hasS, serverID = hasSD, sd.Version
	}
	// Equal content clears a stale conflict, unless the copy holds different text (then it
	// stays conflicted and listed until the user removes the copy).
	if hasL && hasS && ((pe.Source == state.SourceGit && equalText(lf, st.BlobOID)) || (pe.Source == state.SourceDoc && sd.SHA256 != nil && *sd.SHA256 == lf.SHA256)) {
		if hasCopy && localHash(cp) != serverIDHash(pe, st, sd) {
			p.Frozen = append(p.Frozen, Skipped{path, "conflict"})
			return true
		}
		if pe.Source == state.SourceGit {
			c.adoptText(path, lf, st.BlobOID)
		} else {
			c.adoptDoc(path, lf, sd.Version)
		}
		if hasCopy {
			p.Resolve = append(p.Resolve, Resolution{path, "clear_conflict"})
		}
		return true
	}
	switch {
	case !hasS && hasL:
		// The server deleted the file while it was conflicted: original kept, copy removed if
		// unedited, uploaded as new ("re-added").
		p.Resolve = append(p.Resolve, Resolution{path, "drop_copy"})
		c.uploadNew(path, lf, true)
	case !hasS && !hasL:
		p.Resolve = append(p.Resolve, Resolution{path, "drop_copy"})
		p.Resolve = append(p.Resolve, Resolution{path, "forget"})
	case hasCopy && !hasL:
		// The user deleted the original and kept the copy: the copy becomes the
		// original, recorded with the server version it came from as base (never its own
		// bytes), so an edited copy uploads and the server merges.
		if cp.Kind == scan.KindSkip && cp.SkipReason != "conflict_copy" || cp.Placeholder {
			p.Frozen = append(p.Frozen, Skipped{path, "conflict"})
			return true
		}
		p.Resolve = append(p.Resolve, Resolution{path, "keep_copy"})
	case !hasCopy && hasL:
		// The user deleted the copy and kept the original: upload against the server version
		// the copy came from, so the server merges any later change.
		p.Resolve = append(p.Resolve, Resolution{path, "keep_local"})
		if pe.Source == state.SourceDoc {
			p.DocUploads = append(p.DocUploads, DocUpload{Path: path, BaseVersion: sp(cf.ServerBase)})
		} else {
			p.TextUploads = append(p.TextUploads, TextUpload{Path: path, BaseCommit: sp(cf.ServerBaseCommit)})
		}
	case serverID != cf.ServerBase && localHash(cp) == cf.CopyHash:
		p.Resolve = append(p.Resolve, Resolution{path, "refresh_copy"})
	case hasCopy && hasL:
		p.Frozen = append(p.Frozen, Skipped{path, "conflict"})
	default: // both gone: a local delete against the server version the copy came from
		p.Resolve = append(p.Resolve, Resolution{path, "forget_conflict"})
		if pe.Source == state.SourceDoc {
			p.DocDeletes = append(p.DocDeletes, DocDelete{Path: path, BaseVersion: cf.ServerBase})
		} else {
			p.TextDeletes = append(p.TextDeletes, TextDelete{Path: path, BaseCommit: cf.ServerBaseCommit})
		}
	}
	return true
}
