package classify

import (
	"fmt"
	"testing"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/hash"
	"github.com/aiblewmymind/bridget-cli/internal/scan"
	"github.com/aiblewmymind/bridget-cli/internal/state"
)

const head = "c1"

func text(path, content string) scan.LocalFile {
	b := []byte(content)
	return scan.LocalFile{Path: path, Kind: scan.KindText, BlobOID: hash.BlobOID(b), LFBlobOID: hash.BlobOID(hash.ToEOL(b, "lf")), NormHash: hash.NormText(b), EOL: hash.EOLStyle(b), Size: int64(len(b)), MtimeNs: 1}
}

func entry(content string) state.Entry {
	b := []byte(content)
	return state.Entry{Source: state.SourceGit, Base: hash.BlobOID(b), BaseCommit: "c0", LocalHash: hash.BlobOID(b), NormHash: hash.NormText(b), EOL: hash.EOLStyle(b), Size: int64(len(b)), MtimeNs: 1}
}

func srv(files map[string]string) api.StateResp {
	h := head
	r := api.StateResp{Head: api.Head{Version: &h, Generation: 5}, DeleteGuard: api.DeleteGuard{Limit: 20}, ServerOwned: []string{"bridget-documents.md", "bridget-projects.md"}}
	for p, c := range files {
		r.Files = append(r.Files, api.FileEntry{Path: p, BlobOID: hash.BlobOID([]byte(c)), Size: int64(len(c))})
	}
	return r
}

type tc struct {
	prev  map[string]state.Entry
	local map[string]scan.LocalFile
	srv   api.StateResp
	in    func(*Input)
}

func build(t tc) Plan {
	prev := state.New("f")
	prev.Recovery = false
	prev.HeadGeneration = 5
	prev.HeadVersion = "c0"
	for k, v := range t.prev {
		prev.Files[k] = v
	}
	loc := scan.Scan{Files: map[string]scan.LocalFile{}}
	for k, v := range t.local {
		loc.Files[k] = v
	}
	in := Input{Prev: prev, Local: loc, Server: t.srv, OS: "darwin"}
	if t.in != nil {
		t.in(&in)
	}
	return Build(in)
}

func L(fs ...scan.LocalFile) map[string]scan.LocalFile {
	m := map[string]scan.LocalFile{}
	for _, f := range fs {
		m[f.Path] = f
	}
	return m
}

// --- the nine rows ---

func TestClassify_SameSameNothing(t *testing.T) {
	p := build(tc{prev: map[string]state.Entry{"a": entry("x")}, local: L(text("a", "x")), srv: srv(map[string]string{"a": "x"})})
	if p.Writes() != 0 || len(p.Adopt) != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_ChangedSameUploads(t *testing.T) {
	p := build(tc{prev: map[string]state.Entry{"a": entry("x")}, local: L(text("a", "y")), srv: srv(map[string]string{"a": "x"})})
	if len(p.TextUploads) != 1 || *p.TextUploads[0].BaseCommit != "c0" {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_SameChangedDownloads(t *testing.T) {
	p := build(tc{prev: map[string]state.Entry{"a": entry("x")}, local: L(text("a", "x")), srv: srv(map[string]string{"a": "z"})})
	if len(p.Downloads) != 1 || !p.Downloads[0].Over {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_ChangedChangedUploadsWithBase(t *testing.T) {
	p := build(tc{prev: map[string]state.Entry{"a": entry("x")}, local: L(text("a", "y")), srv: srv(map[string]string{"a": "z"})})
	if len(p.TextUploads) != 1 || *p.TextUploads[0].BaseCommit != "c0" || len(p.Downloads) != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_LocalAbsentServerSameDeletesOnServer(t *testing.T) {
	p := build(tc{prev: map[string]state.Entry{"a": entry("x")}, srv: srv(map[string]string{"a": "x"})})
	if len(p.TextDeletes) != 1 || p.ServerDeleteCount != 1 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_ServerAbsentLocalUnchangedDeletesLocally(t *testing.T) {
	p := build(tc{prev: map[string]state.Entry{"a": entry("x")}, local: L(text("a", "x")), srv: srv(nil)})
	if len(p.LocalDeletes) != 1 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_ServerAbsentLocalChangedReadds(t *testing.T) {
	p := build(tc{prev: map[string]state.Entry{"a": entry("x")}, local: L(text("a", "y")), srv: srv(nil)})
	if len(p.TextUploads) != 1 || p.TextUploads[0].BaseCommit != nil || !p.TextUploads[0].Readded {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_NewLocalServerAbsentUploadsNew(t *testing.T) {
	p := build(tc{local: L(text("a", "y")), srv: srv(nil)})
	if len(p.TextUploads) != 1 || p.TextUploads[0].BaseCommit != nil {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_NewLocalServerDifferentMakesCopy(t *testing.T) {
	p := build(tc{local: L(text("a", "y")), srv: srv(map[string]string{"a": "z"})})
	if len(p.ConflictCopies) != 1 || len(p.TextUploads) != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_EOLOnlyChangeIsUnchanged(t *testing.T) {
	p := build(tc{prev: map[string]state.Entry{"a": entry("x\ny\n")}, local: L(text("a", "x\r\ny\r\n")), srv: srv(map[string]string{"a": "x\ny\n"})})
	if len(p.TextUploads) != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_EqualContentAdopts(t *testing.T) {
	p := build(tc{local: L(text("a", "same")), srv: srv(map[string]string{"a": "same"})})
	if len(p.Adopt) != 1 || p.Adopt[0].Entry.BaseCommit != head || p.Writes() != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_EOLOnlyAdoptViaLF(t *testing.T) {
	p := build(tc{local: L(text("a", "x\r\n")), srv: srv(map[string]string{"a": "x\n"})})
	if len(p.Adopt) != 1 || p.Adopt[0].Entry.EOL != "lf" {
		t.Fatalf("%+v", p)
	}
}

// --- conflicts ---

func conflicted(server string) state.Entry {
	e := entry("base")
	e.Conflict = &state.Conflict{CopyPath: "a.from-ChatGPT", ServerBase: hash.BlobOID([]byte(server)), ServerBaseCommit: "c0", CopyHash: hash.BlobOID([]byte(server))}
	return e
}

func copyFile(content string) scan.LocalFile {
	f := text("a.from-ChatGPT", content)
	f.SkipReason = "conflict_copy"
	return f
}

func TestClassify_ConflictRefreshCopy(t *testing.T) {
	p := build(tc{prev: map[string]state.Entry{"a": conflicted("s1")}, local: L(text("a", "mine"), copyFile("s1")), srv: srv(map[string]string{"a": "s2"})})
	if len(p.Resolve) != 1 || p.Resolve[0].Kind != "refresh_copy" || len(p.TextUploads)+len(p.Downloads) != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_ConflictKeepLocal(t *testing.T) {
	p := build(tc{prev: map[string]state.Entry{"a": conflicted("s1")}, local: L(text("a", "mine")), srv: srv(map[string]string{"a": "s1"})})
	if len(p.Resolve) != 1 || p.Resolve[0].Kind != "keep_local" || len(p.TextUploads) != 1 || *p.TextUploads[0].BaseCommit != "c0" {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_ConflictKeepCopy(t *testing.T) {
	// original deleted, copy kept → the copy becomes the original.
	p := build(tc{prev: map[string]state.Entry{"a": conflicted("s1")}, local: L(copyFile("user merge")), srv: srv(map[string]string{"a": "s1"})})
	if len(p.Resolve) != 1 || p.Resolve[0].Kind != "keep_copy" || p.ServerDeleteCount != 0 || len(p.Downloads) != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_CopyShapedSharedFileSyncs(t *testing.T) {
	// a tracked file named like a copy is an ordinary file.
	f := text("feedback.from-client.md", "edited here")
	f.CopyLike = true
	p := build(tc{prev: map[string]state.Entry{"feedback.from-client.md": entry("v1")}, local: L(f, text("feedback.md", "x")), srv: srv(map[string]string{"feedback.from-client.md": "v1", "feedback.md": "x"})})
	if len(p.TextUploads) != 1 {
		t.Fatalf("%+v", p)
	}
	// untracked, original beside it → a lost-record copy: never shared
	g := text("brief.from-ChatGPT.md", "copy")
	g.CopyLike = true
	p = build(tc{local: L(g, text("brief.md", "x")), srv: srv(map[string]string{"brief.md": "x"})})
	if len(p.TextUploads) != 0 || p.Frozen[0].Reason != "conflict_copy" {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_ConflictBothPresentStays(t *testing.T) {
	p := build(tc{prev: map[string]state.Entry{"a": conflicted("s1")}, local: L(text("a", "mine"), copyFile("s1")), srv: srv(map[string]string{"a": "s1"})})
	if p.Writes() != 0 || len(p.Frozen) != 2 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_ConflictBothGoneDeletes(t *testing.T) {
	p := build(tc{prev: map[string]state.Entry{"a": conflicted("s1")}, srv: srv(map[string]string{"a": "s1"})})
	if len(p.TextDeletes) != 1 || p.TextDeletes[0].BaseCommit != "c0" {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_CopyEditedByUserNotOverwritten(t *testing.T) {
	// An edited copy is never refreshed: the conflict stays listed, nothing is written.
	p := build(tc{prev: map[string]state.Entry{"a": conflicted("s1")}, local: L(text("a", "mine"), copyFile("user edited")), srv: srv(map[string]string{"a": "s2"})})
	if p.Writes() != 0 || len(p.Resolve) != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_ServerDeleteWhileConflicted(t *testing.T) {
	p := build(tc{prev: map[string]state.Entry{"a": conflicted("s1")}, local: L(text("a", "mine"), copyFile("s1")), srv: srv(nil)})
	if len(p.TextUploads) != 1 || !p.TextUploads[0].Readded || p.Resolve[0].Kind != "drop_copy" {
		t.Fatalf("%+v", p)
	}
}

// --- recovery ---

func recovering(in *Input) { in.Prev.Recovery = true }

func TestClassify_RecoveryNeverUploadsOrDeletesWithoutConfirm(t *testing.T) {
	p := build(tc{prev: map[string]state.Entry{"gone": entry("g")}, local: L(text("mine", "m"), text("both", "local")), srv: srv(map[string]string{"both": "server", "srvonly": "s"}), in: recovering})
	if len(p.TextUploads)+len(p.TextDeletes)+len(p.LocalDeletes) != 0 {
		t.Fatalf("recovery wrote: %+v", p)
	}
	if len(p.Held) != 1 || p.NeedsConfirm == nil || p.NeedsConfirm.Reason != "recovery" || len(p.ConflictCopies) != 1 || len(p.Downloads) != 1 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_RecoveryAcceptLocalUploads(t *testing.T) {
	p := build(tc{local: L(text("mine", "m")), srv: srv(nil), in: func(in *Input) { in.Prev.Recovery = true; in.AcceptLocal = true }})
	if len(p.TextUploads) != 1 || p.NeedsConfirm != nil {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_RecoveryRunsNonUploadsThenConfirms(t *testing.T) {
	p := build(tc{local: L(text("mine", "m"), text("same", "s")), srv: srv(map[string]string{"same": "s", "new": "n"}), in: recovering})
	if len(p.Adopt) != 1 || len(p.Downloads) != 1 || p.NeedsConfirm.Reason != "recovery" {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_GenerationRegressionEntersRecovery(t *testing.T) {
	s := srv(map[string]string{"a": "x"})
	s.Head.Generation = 2
	p := build(tc{prev: map[string]state.Entry{"a": entry("x"), "b": entry("y")}, local: L(text("a", "x")), srv: s})
	if !p.Recovery || len(p.TextDeletes) != 0 {
		t.Fatalf("%+v", p)
	}
}

// --- not downloaded, frozen ---

func TestClassify_CaseClashSkipped(t *testing.T) {
	p := build(tc{local: L(text("Brief.md", "x")), srv: srv(map[string]string{"brief.md": "y"}), in: func(in *Input) { in.Local.CaseInsensitive = true }})
	found := false
	for _, s := range p.NotDownloaded {
		found = found || (s.Path == "brief.md" && s.Reason == "case_clash")
	}
	if !found || len(p.Downloads) != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_WindowsNameSkippedOnWindowsOnly(t *testing.T) {
	s := srv(map[string]string{"CON.md": "x"})
	p := build(tc{srv: s, in: func(in *Input) { in.OS = "windows" }})
	if len(p.Downloads) != 0 || p.NotDownloaded[0].Reason != "windows_name" {
		t.Fatalf("%+v", p)
	}
	if p := build(tc{srv: s}); len(p.Downloads) != 1 {
		t.Fatalf("mac must download: %+v", p)
	}
}

func TestClassify_IgnoredFileNotDeletedOnServer(t *testing.T) {
	f := text("a.log", "x")
	f.Kind, f.SkipReason = scan.KindSkip, "ignored"
	p := build(tc{prev: map[string]state.Entry{"a.log": entry("x")}, local: L(f), srv: srv(map[string]string{"a.log": "x"})})
	if p.ServerDeleteCount != 0 || p.Writes() != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_UnsyncedFrozenUntilChanged(t *testing.T) {
	e := entry("x")
	f := text(".git /x", "content")
	e.Unsynced = &state.Unsynced{Reason: "name_refused", LocalHash: f.BlobOID}
	p := build(tc{prev: map[string]state.Entry{".git /x": e}, local: L(f), srv: srv(nil)})
	if p.Writes() != 0 || p.Frozen[0].Reason != "name_refused" {
		t.Fatalf("%+v", p)
	}
	p = build(tc{prev: map[string]state.Entry{".git /x": e}, local: L(text(".git /x", "edited")), srv: srv(nil)})
	if len(p.TextUploads) != 1 {
		t.Fatalf("edited unsynced file must be tried again: %+v", p)
	}
}

func TestClassify_ServerOwnedNeverUploads(t *testing.T) {
	p := build(tc{prev: map[string]state.Entry{"bridget-documents.md": entry("list")}, local: L(text("bridget-documents.md", "edited locally")), srv: srv(map[string]string{"bridget-documents.md": "list"})})
	if len(p.TextUploads) != 0 || len(p.Downloads) != 1 || !p.Downloads[0].Owned {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_MassDeleteNeedsConfirm(t *testing.T) {
	prev := map[string]state.Entry{}
	files := map[string]string{}
	for i := 0; i < 21; i++ {
		k := fmt.Sprintf("f%02d", i)
		prev[k] = entry(k)
		files[k] = k
	}
	p := build(tc{prev: prev, srv: srv(files)})
	if p.NeedsConfirm == nil || p.NeedsConfirm.Reason != "mass_delete" || p.NeedsConfirm.Deletes != 21 || p.NeedsConfirm.Limit != 20 {
		t.Fatalf("%+v", p.NeedsConfirm)
	}
	p = build(tc{prev: prev, srv: srv(files), in: func(in *Input) { in.AllowDeletes = true }})
	if p.NeedsConfirm != nil {
		t.Fatal("--allow-deletes clears the guard")
	}
}

func TestClassify_TruncatedHeadForbidsDeletes(t *testing.T) {
	s := srv(map[string]string{"a": "x"})
	s.Head.Truncated = true
	p := build(tc{prev: map[string]state.Entry{"a": entry("x")}, srv: s})
	if p.NeedsConfirm == nil || p.NeedsConfirm.Reason != "mass_delete" {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_LocalMassDeleteNeedsConfirm(t *testing.T) {
	prev := map[string]state.Entry{}
	loc := map[string]scan.LocalFile{}
	for i := 0; i < 21; i++ {
		k := fmt.Sprintf("f%02d", i)
		prev[k] = entry(k)
		loc[k] = text(k, k)
	}
	p := build(tc{prev: prev, local: loc, srv: srv(nil)})
	if p.NeedsConfirm == nil || p.NeedsConfirm.Reason != "local_mass_delete" {
		t.Fatalf("%+v", p.NeedsConfirm)
	}
}

func doc(path, content string) scan.LocalFile {
	return scan.LocalFile{Path: path, Kind: scan.KindDoc, SHA256: hash.SHA256Bytes([]byte(content)), Size: int64(len(content)), MtimeNs: 1}
}

func srvDoc(s api.StateResp, path, version string, sha *string) api.StateResp {
	s.Documents = append(s.Documents, api.DocEntry{Path: path, Version: version, SHA256: sha})
	return s
}

func TestClassify_DocNullSHA256ComparesBeforeAdopt(t *testing.T) {
	p := build(tc{local: L(doc("d.pdf", "x")), srv: srvDoc(srv(nil), "d.pdf", "d3", nil)})
	if len(p.Downloads) != 1 || !p.Downloads[0].CompareOnly {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_DocNullSHA256DifferentMakesCopy(t *testing.T) {
	// CompareOnly: the executor compares the downloaded bytes; a difference becomes a
	// conflict copy and never an overwrite. The plan marks it CompareOnly, Over.
	p := build(tc{prev: map[string]state.Entry{"d.pdf": {Source: state.SourceDoc, Base: "d2", LocalHash: hash.SHA256Bytes([]byte("x")), Size: 1, MtimeNs: 1}}, local: L(doc("d.pdf", "x")), srv: srvDoc(srv(nil), "d.pdf", "d3", nil)})
	if len(p.Downloads) != 1 || !p.Downloads[0].CompareOnly {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_DocNullSHA256SkippedWhenServerEqualsBase(t *testing.T) {
	p := build(tc{prev: map[string]state.Entry{"d.pdf": {Source: state.SourceDoc, Base: "d3", LocalHash: hash.SHA256Bytes([]byte("x")), Size: 1, MtimeNs: 1}}, local: L(doc("d.pdf", "x")), srv: srvDoc(srv(nil), "d.pdf", "d3", nil)})
	if p.Writes() != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_SkippedLocalFileFrozen(t *testing.T) {
	for _, r := range []string{"ignored", "too_large", "media", "binary", "symlink", "windows_name", "held", "case_clash", "placeholder_new"} {
		f := text("a", "x")
		f.Kind, f.SkipReason = scan.KindSkip, r
		p := build(tc{prev: map[string]state.Entry{"a": entry("x")}, local: L(f), srv: srv(map[string]string{"a": "changed"})})
		if p.Writes() != 0 || len(p.Frozen) != 1 || p.Frozen[0].Reason != r {
			t.Errorf("%s: %+v", r, p)
		}
	}
}

func TestClassify_IgnoredAbsentPathNotDeletedLocally(t *testing.T) {
	// A server file under an ignored, undescended folder: no download, no delete.
	p := build(tc{prev: map[string]state.Entry{"node_modules/x.js": entry("x")}, srv: srv(map[string]string{"node_modules/x.js": "x"})})
	if p.Writes() != 0 || p.ServerDeleteCount != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_KindChangeCountedAndFirst(t *testing.T) {
	prev := map[string]state.Entry{"x.md": entry("x"), "notes.pdf": entry("t")}
	p := build(tc{prev: prev, local: L(text("x.md", "x"), doc("notes.pdf", "binary")), srv: srv(map[string]string{"x.md": "x", "notes.pdf": "t", "y": "y"})})
	if len(p.TextDeletes) != 1 || !p.TextDeletes[0].KindChange || p.ServerDeleteCount != 1 || len(p.DocUploads) != 1 {
		t.Fatalf("%+v", p)
	}
}

// --- rule 9 rows ---

func TestClassify_LocalAbsentServerChanged(t *testing.T) {
	p := build(tc{prev: map[string]state.Entry{"a": entry("x")}, srv: srv(map[string]string{"a": "server edit"})})
	if len(p.Downloads) != 1 || len(p.TextDeletes) != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_BothAbsentForgets(t *testing.T) {
	p := build(tc{prev: map[string]state.Entry{"a": entry("x")}, srv: srv(nil)})
	if len(p.Resolve) != 1 || p.Resolve[0].Kind != "forget" {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_ServerOnlyNoPrevDownloads(t *testing.T) {
	p := build(tc{srv: srv(map[string]string{"a": "x"})})
	if len(p.Downloads) != 1 || p.Downloads[0].Over {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_UnchangedNullBlobForgetsBase(t *testing.T) {
	// Executor rule (commit `unchanged` with blob_oid null → entry dropped); the next pass
	// then sees neither side and plans nothing.
	p := build(tc{srv: srv(nil)})
	if p.Writes() != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_ReadMissing(t *testing.T) {
	// A /read `missing` leaves nothing written; next pass the server no longer lists it.
	p := build(tc{prev: map[string]state.Entry{}, srv: srv(nil)})
	if p.Writes() != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_ReadUnreadableFrozen(t *testing.T) {
	e := state.Entry{Source: state.SourceGit, Base: hash.BlobOID([]byte("\x00bin")), Unsynced: &state.Unsynced{Reason: "server_not_text"}}
	p := build(tc{prev: map[string]state.Entry{"b": e}, srv: srv(map[string]string{"b": "\x00bin"})})
	if p.Writes() != 0 || p.Frozen[0].Reason != "server_not_text" {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_NFCCollisionKeepsServerSpelling(t *testing.T) {
	// Server holds the NFD spelling; local holds the NFC one. Nothing is written over the
	// local file; both are listed.
	p := build(tc{local: L(text("café.md", "local")), srv: srv(map[string]string{"café.md": "server"})})
	if len(p.Downloads) != 0 || len(p.NotDownloaded) == 0 {
		t.Fatalf("%+v", p)
	}
}

// --- code projects ---

func projectScan(in *Input, dirs ...string) {
	for _, d := range dirs {
		in.Local.Projects = append(in.Local.Projects, api.Project{Path: d})
	}
}

func TestClassify_ProjectFilesNeverDeletedOnServer(t *testing.T) {
	p := build(tc{prev: map[string]state.Entry{"app/a.md": entry("x"), "app/b.md": entry("y")}, srv: srv(map[string]string{"app/a.md": "x", "app/b.md": "y"}), in: func(in *Input) { projectScan(in, "app") }})
	if p.ServerDeleteCount != 0 || p.Writes() != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_ServerFileInsideProjectNotDownloaded(t *testing.T) {
	p := build(tc{srv: srv(map[string]string{"app/new.md": "x"}), in: func(in *Input) { projectScan(in, "app") }})
	if len(p.Downloads) != 0 || p.NotDownloaded[0].Reason != "in_project" {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_ServerFileAtProjectPathNotDownloaded(t *testing.T) {
	p := build(tc{srv: srv(map[string]string{"app": "a file where the project folder is"}), in: func(in *Input) { projectScan(in, "app") }})
	if len(p.Downloads) != 0 || p.NotDownloaded[0].Reason != "in_project" {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_ProjectRemovedResumesNormalSync(t *testing.T) {
	p := build(tc{prev: map[string]state.Entry{"app/a.md": entry("x")}, local: L(text("app/a.md", "edited")), srv: srv(map[string]string{"app/a.md": "x"})})
	if len(p.TextUploads) != 1 {
		t.Fatalf("%+v", p)
	}
}

func TestClassify_OmittedProjectNeverTouched(t *testing.T) {
	prev := map[string]state.Entry{"p100/a.md": entry("x")}
	p := build(tc{prev: prev, srv: srv(map[string]string{"p100/a.md": "x", "p100/new.md": "n"}), in: func(in *Input) {
		for i := 0; i < 100; i++ {
			projectScan(in, fmt.Sprintf("p%03d", i+200))
		}
		in.Local.ProjectsOmitted = []string{"p100"}
	}})
	if p.ServerDeleteCount != 0 || len(p.Downloads) != 0 || p.Writes() != 0 {
		t.Fatalf("%+v", p)
	}
}
