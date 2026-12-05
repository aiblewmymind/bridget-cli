// Package scan walks the linked folder and describes every file: text, document or skipped,
// with the hashes the classifier compares. It never writes and never opens a placeholder.
package scan

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/hash"
	"github.com/aiblewmymind/bridget-cli/internal/projects"
	"github.com/aiblewmymind/bridget-cli/internal/state"
	"github.com/go-git/go-git/v5/plumbing/format/gitignore"
	"golang.org/x/text/unicode/norm"
)

type Kind string

const (
	KindText Kind = "text"
	KindDoc  Kind = "doc"
	KindSkip Kind = "skip"
)

// FolderIDFile is the one file of ours inside the linked folder.
const FolderIDFile = ".amplifiers-folder-id"

type LocalFile struct {
	Path       string
	Kind       Kind
	SkipReason string // too_large | media | binary | symlink | placeholder_new | held | windows_name | case_clash | ignored | server_owned | conflict_copy
	Size       int64
	MtimeNs    int64
	BlobOID    string
	NormHash   string
	LFBlobOID  string // blob id of the text with CRLF→LF (equality with a server blob)
	EOL        string
	SHA256     string
	Mime       string
	// CopyLike: the name has the conflict-copy shape (<stem>.from-<label>[.ext]).
	CopyLike bool
	// Placeholder: present, never read.
	Placeholder bool
	// Abs is the path on disk (the original spelling).
	Abs string
}

type Scan struct {
	Root            string
	Files           map[string]LocalFile
	CaseInsensitive bool
	Projects        []api.Project
	ProjectsOmitted []string
	ignoredDirs     []string
	unreadableDirs  []string
	matcher         gitignore.Matcher
	serverExcludes  gitignore.Matcher
}

// AttrReader decides placeholders from lstat metadata only.
type AttrReader interface {
	IsPlaceholder(path string, fi fs.FileInfo) bool
}

type Options struct {
	Root           string
	Limits         api.Limits
	DocTypes       *api.DocumentTypes
	ServerExcludes []string
	ServerOwned    []string
	Prev           state.State
	Now            time.Time
	Attr           AttrReader
	// Open is replaceable in tests to count reads.
	Open func(name string) (io.ReadCloser, error)
}

// DefaultDocExtensions is the fallback list when /state has no document_types.
var DefaultDocExtensions = []string{"pdf", "docx", "pptx", "xlsx", "odt", "ods", "odp", "rtf", "jpg", "jpeg", "png", "webp", "gif", "heic", "heif", "csv"}

const defaultCSVMin = 1048577

var mediaExt = map[string]bool{"mp4": true, "mov": true, "avi": true, "mkv": true, "webm": true, "mp3": true, "wav": true, "m4a": true, "aac": true, "flac": true, "ogg": true}

var mimeByExt = map[string]string{
	"pdf": "application/pdf", "docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	"pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	"xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	"odt":  "application/vnd.oasis.opendocument.text", "ods": "application/vnd.oasis.opendocument.spreadsheet",
	"odp": "application/vnd.oasis.opendocument.presentation", "rtf": "application/rtf",
	"jpg": "image/jpeg", "jpeg": "image/jpeg", "png": "image/png", "webp": "image/webp", "gif": "image/gif",
	"heic": "image/heic", "heif": "image/heif", "csv": "text/csv",
	"ttf": "font/ttf", "otf": "font/otf", "woff": "font/woff", "woff2": "font/woff2",
}

// MimeFor returns the upload content type for a document path.
func MimeFor(p string) string {
	if m, ok := mimeByExt[ext(p)]; ok {
		return m
	}
	return "application/octet-stream"
}

func ext(p string) string { return strings.ToLower(strings.TrimPrefix(path.Ext(p), ".")) }

// NFC normalises a slash path.
func NFC(p string) string { return norm.NFC.String(filepath.ToSlash(p)) }

// alwaysExcludedDir reports directory names never descended into.
func alwaysExcludedDir(name string) bool { return name == ".git" || name == "node_modules" }

func alwaysExcludedFile(rel, name string) bool {
	switch name {
	case ".DS_Store", "Thumbs.db", "desktop.ini":
		return true
	}
	return rel == ".claude/settings.local.json"
}

// IsUnreadable reports whether an absent path lies under a folder that couldn't be listed:
// its state is unknown, so it is never treated as deleted.
func (s *Scan) IsUnreadable(p string) bool {
	for _, d := range s.unreadableDirs {
		if p == d || strings.HasPrefix(p, d+"/") {
			return true
		}
	}
	return false
}

// IsIgnored reports whether a path (present or not) is ignored: always-excluded, under an
// ignored or excluded directory, or matched by .gitignore / server excludes.
func (s *Scan) IsIgnored(p string) bool {
	for _, d := range s.ignoredDirs {
		if p == d || strings.HasPrefix(p, d+"/") {
			return true
		}
	}
	parts := strings.Split(p, "/")
	for _, c := range parts[:len(parts)-1] {
		if alwaysExcludedDir(c) {
			return true
		}
	}
	if alwaysExcludedFile(p, parts[len(parts)-1]) {
		return true
	}
	if s.matcher != nil && s.matcher.Match(parts, false) {
		return true
	}
	if s.serverExcludes != nil && s.serverExcludes.Match(parts, false) {
		return true
	}
	return false
}

// InSkipSet reports whether p is inside (or is) a code project: Projects ∪ ProjectsOmitted.
func (s *Scan) InSkipSet(p string) bool {
	for _, pr := range s.Projects {
		if p == pr.Path || strings.HasPrefix(p, pr.Path+"/") {
			return true
		}
	}
	for _, d := range s.ProjectsOmitted {
		if p == d || strings.HasPrefix(p, d+"/") {
			return true
		}
	}
	return false
}

// SkipSet is the project folders (listed and omitted).
func (s *Scan) SkipSet() []string {
	out := make([]string, 0, len(s.Projects)+len(s.ProjectsOmitted))
	for _, p := range s.Projects {
		out = append(out, p.Path)
	}
	return append(out, s.ProjectsOmitted...)
}

// Run scans o.Root.
func Run(ctx context.Context, o Options) (Scan, error) {
	if o.Attr == nil {
		o.Attr = DefaultAttr{}
	}
	if o.Open == nil {
		o.Open = func(n string) (io.ReadCloser, error) { return os.Open(n) }
	}
	if o.Limits.MaxFileBytes == 0 {
		o.Limits = api.DefaultLimits
	}
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	docExt := map[string]bool{}
	csvMin := int64(defaultCSVMin)
	if o.DocTypes != nil && len(o.DocTypes.Extensions) > 0 {
		for _, e := range o.DocTypes.Extensions {
			docExt[strings.ToLower(e)] = true
		}
		if o.DocTypes.CSVMinBytes > 0 {
			csvMin = o.DocTypes.CSVMinBytes
		}
	} else {
		for _, e := range DefaultDocExtensions {
			docExt[e] = true
		}
	}
	owned := map[string]bool{}
	for _, p := range o.ServerOwned {
		owned[p] = true
	}
	copies := map[string]bool{}
	for _, e := range o.Prev.Files {
		if e.Conflict != nil {
			copies[e.Conflict.CopyPath] = true
		}
	}
	sc := Scan{Root: o.Root, Files: map[string]LocalFile{}}
	sc.CaseInsensitive = probeCase(o.Root)
	var patterns []gitignore.Pattern
	if len(o.ServerExcludes) > 0 {
		var sp []gitignore.Pattern
		for _, l := range o.ServerExcludes {
			sp = append(sp, gitignore.ParsePattern(l, nil))
		}
		sc.serverExcludes = gitignore.NewMatcher(sp)
	}
	racy := o.Now.Truncate(time.Second).UnixNano()
	type pending struct {
		rel string
		lf  LocalFile
	}
	var stubs []pending
	var projectDirs []string

	readIgnore := func(absDir string, domain []string) {
		b, err := os.ReadFile(filepath.Join(absDir, ".gitignore"))
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimRight(line, "\r")
			if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
				continue
			}
			patterns = append(patterns, gitignore.ParsePattern(line, domain))
		}
	}
	readIgnore(o.Root, nil)
	matcher := func() gitignore.Matcher { return gitignore.NewMatcher(patterns) }
	m := matcher()

	err := filepath.WalkDir(o.Root, func(abs string, d fs.DirEntry, werr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if werr != nil {
			if abs == o.Root {
				return werr
			}
			// Unreadable entry or folder: unknown, never absent (never deleted on the server,
			// never written over, listed).
			if relOS, rerr := filepath.Rel(o.Root, abs); rerr == nil {
				rel := NFC(relOS)
				if d != nil && !d.IsDir() {
					sc.Files[rel] = LocalFile{Path: rel, Abs: abs, Kind: KindSkip, SkipReason: "unreadable"}
				} else {
					sc.unreadableDirs = append(sc.unreadableDirs, rel)
				}
			}
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if abs == o.Root {
			return nil
		}
		relOS, _ := filepath.Rel(o.Root, abs)
		rel := NFC(relOS)
		parts := strings.Split(rel, "/")
		name := d.Name()
		if d.IsDir() {
			if alwaysExcludedDir(name) {
				return filepath.SkipDir
			}
			if m.Match(parts, true) || (sc.serverExcludes != nil && sc.serverExcludes.Match(parts, true)) {
				sc.ignoredDirs = append(sc.ignoredDirs, rel)
				return filepath.SkipDir
			}
			if _, err := os.Lstat(filepath.Join(abs, ".git")); err == nil {
				projectDirs = append(projectDirs, rel)
				return filepath.SkipDir
			}
			readIgnore(abs, parts)
			m = matcher()
			return nil
		}
		if rel == FolderIDFile {
			return nil
		}
		fi, err := os.Lstat(abs)
		if err != nil {
			sc.Files[rel] = LocalFile{Path: rel, Abs: abs, Kind: KindSkip, SkipReason: "unreadable"}
			return nil
		}
		lf := LocalFile{Path: rel, Abs: abs, Size: fi.Size(), MtimeNs: fi.ModTime().UnixNano()}
		if fi.Mode()&fs.ModeSymlink != 0 {
			lf.Kind, lf.SkipReason = KindSkip, "symlink"
			sc.Files[rel] = lf
			return nil
		}
		if IsTempName(name) {
			return nil // our own interrupted temp file: never synced
		}
		// Placeholder check first, before the irregular-file filter: on Windows (Go ≥ 1.23) a
		// cloud-drive file is a reparse point reported as irregular (review C2).
		if !fi.Mode().IsRegular() {
			switch {
			case o.Attr.IsPlaceholder(abs, fi):
				lf.Placeholder = true
				sc.Files[rel] = placeholderEntry(lf, o.Prev)
				return nil
			case IsCloudFile(o.Attr, abs, fi):
				// a hydrated cloud-drive file: its data is local and readable
			default:
				lf.Kind, lf.SkipReason = KindSkip, "unreadable"
				sc.Files[rel] = lf
				return nil
			}
		}
		// iCloud stub: .<name>.icloud → <name>, a placeholder.
		if strings.HasPrefix(name, ".") && strings.HasSuffix(name, ".icloud") && len(name) > len(".x.icloud")-1 {
			orig := strings.TrimSuffix(strings.TrimPrefix(name, "."), ".icloud")
			if orig != "" {
				origRel := path.Join(path.Dir(rel), orig)
				if path.Dir(rel) == "." {
					origRel = orig
				}
				stubs = append(stubs, pending{origRel, LocalFile{Path: origRel, Abs: filepath.Join(filepath.Dir(abs), orig), Placeholder: true}})
				return nil
			}
		}
		if alwaysExcludedFile(rel, name) {
			return nil
		}
		// Placeholder check first, before any fast path or read.
		if o.Attr.IsPlaceholder(abs, fi) {
			lf.Placeholder = true
			sc.Files[rel] = placeholderEntry(lf, o.Prev)
			return nil
		}
		if m.Match(parts, false) || (sc.serverExcludes != nil && sc.serverExcludes.Match(parts, false)) {
			lf.Kind, lf.SkipReason = KindSkip, "ignored"
			sc.Files[rel] = lf
			return nil
		}
		if _, dup := sc.Files[rel]; dup {
			lf.Kind, lf.SkipReason = KindSkip, "case_clash"
			sc.Files[rel+"\x00"+relOS] = lf
			return nil
		}
		// Fast path: unchanged size and mtime, not racy.
		if prev, ok := o.Prev.Files[rel]; ok && prev.Unsynced == nil && prev.Size == lf.Size && prev.MtimeNs == lf.MtimeNs && lf.MtimeNs < racy && prev.LocalHash != "" {
			if prev.Source == state.SourceDoc {
				lf.Kind, lf.SHA256, lf.Mime = KindDoc, prev.LocalHash, MimeFor(rel)
			} else {
				lf.Kind, lf.BlobOID, lf.NormHash, lf.EOL = KindText, prev.LocalHash, prev.NormHash, prev.EOL
			}
			lf = mark(lf, owned, copies)
			sc.Files[rel] = lf
			return nil
		}
		lf, err = classifyFile(o, lf, docExt, csvMin)
		if err != nil {
			lf.Kind, lf.SkipReason = KindSkip, "unreadable"
			sc.Files[rel] = lf
			return nil
		}
		lf = mark(lf, owned, copies)
		sc.Files[rel] = lf
		return nil
	})
	if err != nil {
		return Scan{}, err
	}
	sc.matcher = gitignore.NewMatcher(patterns)
	// iCloud stubs become placeholder entries for their original names.
	for _, st := range stubs {
		if _, real := sc.Files[st.rel]; real {
			continue
		}
		sc.Files[st.rel] = placeholderEntry(st.lf, o.Prev)
	}
	// Cloud-drive conflict copies count as copies only when their original sibling exists.
	host, _ := os.Hostname()
	for rel, lf := range sc.Files {
		if lf.Kind == KindSkip {
			continue
		}
		if orig, ok := cloudCopyOriginal(rel, host); ok {
			if _, has := sc.Files[orig]; has {
				lf.Kind, lf.SkipReason = KindSkip, "ignored"
				sc.Files[rel] = lf
			}
		}
	}
	// Code projects.
	sort.Strings(projectDirs)
	for i, rel := range projectDirs {
		if i >= api.MaxProjects {
			sc.ProjectsOmitted = append(sc.ProjectsOmitted, rel)
			continue
		}
		sc.Projects = append(sc.Projects, projects.Read(filepath.Join(o.Root, filepath.FromSlash(rel)), rel, o.Attr))
	}
	// Files under a project never appear (the walk didn't descend); drop any stub mapped inside.
	for rel := range sc.Files {
		if sc.InSkipSet(rel) {
			delete(sc.Files, rel)
		}
	}
	return sc, nil
}

func mark(lf LocalFile, owned, copies map[string]bool) LocalFile {
	switch {
	case owned[lf.Path]:
		lf.SkipReason = "server_owned"
	case copies[lf.Path]:
		lf.SkipReason = "conflict_copy"
	}
	// A name shaped like a copy is only a candidate: the classifier treats it as a copy when it
	// is untracked and its original sits next to it.
	lf.CopyLike = IsConflictCopyName(lf.Path)
	return lf
}

func placeholderEntry(lf LocalFile, prev state.State) LocalFile {
	lf.Placeholder = true
	p, ok := prev.Files[lf.Path]
	if !ok {
		lf.Kind, lf.SkipReason = KindSkip, "placeholder_new"
		return lf
	}
	if p.Size == lf.Size && p.MtimeNs == lf.MtimeNs && p.LocalHash != "" {
		if p.Source == state.SourceDoc {
			lf.Kind, lf.SHA256, lf.Mime = KindDoc, p.LocalHash, MimeFor(lf.Path)
		} else {
			lf.Kind, lf.BlobOID, lf.NormHash, lf.EOL = KindText, p.LocalHash, p.NormHash, p.EOL
		}
		return lf
	}
	// Metadata changed (or unknown, as for an iCloud stub): held, frozen, never read.
	lf.Kind, lf.SkipReason = KindSkip, "held"
	return lf
}

func classifyFile(o Options, lf LocalFile, docExt map[string]bool, csvMin int64) (LocalFile, error) {
	e := ext(lf.Path)
	isDocExt := docExt[e] && !(e == "csv" && lf.Size < csvMin)
	if lf.Size <= o.Limits.MaxFileBytes && !(isDocExt && e != "csv") {
		f, err := o.Open(lf.Abs)
		if err != nil {
			return lf, err
		}
		b, err := io.ReadAll(io.LimitReader(f, o.Limits.MaxFileBytes+1))
		f.Close()
		if err != nil {
			return lf, err
		}
		lf.Size = int64(len(b))
		if int64(len(b)) <= o.Limits.MaxFileBytes && utf8.Valid(b) && bytes.IndexByte(b, 0) < 0 && !isDocExt {
			lf.Kind = KindText
			lf.BlobOID = hash.BlobOID(b)
			lf.NormHash = hash.NormText(b)
			lf.EOL = hash.EOLStyle(b)
			lf.LFBlobOID = hash.BlobOID(hash.ToEOL(b, "lf"))
			return lf, nil
		}
		if !isDocExt {
			lf.Kind, lf.SkipReason = KindSkip, skipReason(e, lf.Size, o.Limits.MaxFileBytes)
			return lf, nil
		}
	}
	if isDocExt && lf.Size <= o.Limits.DocumentMaxBytes {
		f, err := o.Open(lf.Abs)
		if err != nil {
			return lf, err
		}
		sum, n, err := hash.SHA256(f)
		f.Close()
		if err != nil {
			return lf, err
		}
		lf.Kind, lf.SHA256, lf.Size, lf.Mime = KindDoc, sum, n, MimeFor(lf.Path)
		return lf, nil
	}
	lf.Kind, lf.SkipReason = KindSkip, skipReason(e, lf.Size, o.Limits.MaxFileBytes)
	return lf, nil
}

func skipReason(e string, size, max int64) string {
	switch {
	case mediaExt[e]:
		return "media"
	case size > max:
		return "too_large"
	default:
		return "binary"
	}
}

// cloudCopyOriginal returns the original name a cloud-drive conflict copy belongs to.
func cloudCopyOriginal(rel, host string) (string, bool) {
	dir, base := path.Split(rel)
	e := path.Ext(base)
	stem := strings.TrimSuffix(base, e)
	for _, marker := range []string{" (conflicted copy", " (Conflicted copy"} {
		if i := strings.Index(stem, marker); i > 0 {
			return dir + stem[:i] + e, true
		}
	}
	if host != "" {
		h := strings.ToLower(strings.Split(host, ".")[0])
		if strings.HasSuffix(strings.ToLower(stem), "-"+h) && len(stem) > len(h)+1 {
			return dir + stem[:len(stem)-len(h)-1] + e, true
		}
	}
	// iCloud duplicates: "name 2.ext"
	if i := strings.LastIndex(stem, " "); i > 0 {
		n := stem[i+1:]
		if len(n) > 0 && len(n) <= 2 && strings.Trim(n, "0123456789") == "" {
			return dir + stem[:i] + e, true
		}
	}
	return "", false
}

// probeCase stats the upper-case form of the folder id file; no file is created.
func probeCase(root string) bool {
	if _, err := os.Lstat(filepath.Join(root, FolderIDFile)); err != nil {
		return defaultCaseInsensitive
	}
	_, err := os.Lstat(filepath.Join(root, strings.ToUpper(FolderIDFile)))
	return err == nil
}

// ErrNotDir means the linked folder isn't a directory.
var ErrNotDir = errors.New("not a folder")
