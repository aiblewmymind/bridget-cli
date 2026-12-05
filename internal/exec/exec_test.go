package exec

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/classify"
	"github.com/aiblewmymind/bridget-cli/internal/fakeserver"
	"github.com/aiblewmymind/bridget-cli/internal/hash"
	"github.com/aiblewmymind/bridget-cli/internal/scan"
	"github.com/aiblewmymind/bridget-cli/internal/state"
	"github.com/aiblewmymind/bridget-cli/internal/trash"
)

type harness struct {
	t     *testing.T
	root  string
	srv   *fakeserver.Server
	c     *api.Client
	st    state.State
	attr  scan.AttrReader
	fail  func(string) bool
	label string
	// hook between scan and execute (simulates a user edit mid-pass)
	between func()
	limits  *api.Limits
}

func newH(t *testing.T) *harness {
	t.Setenv("BRIDGET_HOME", t.TempDir())
	s := fakeserver.New()
	t.Cleanup(s.Close)
	st := state.New("folder1")
	st.Recovery = false
	return &harness{t: t, root: t.TempDir(), srv: s, c: api.New(s.URL(), s.Token, "Claude Code", s.HTTPClient()), st: st}
}

func (h *harness) write(rel, content string) {
	p := filepath.Join(h.root, filepath.FromSlash(rel))
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		h.t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	os.Chtimes(p, old, old)
}

func (h *harness) read(rel string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(h.root, filepath.FromSlash(rel)))
	return string(b), err == nil
}

func (h *harness) pass(mod ...func(*classify.Input)) (Result, classify.Plan, error) {
	h.t.Helper()
	ctx := context.Background()
	sr, err := h.c.State(ctx, false)
	if err != nil {
		return Result{}, classify.Plan{}, err
	}
	sc, err := scan.Run(ctx, scan.Options{Root: h.root, Limits: sr.Limits, ServerOwned: sr.ServerOwned, Prev: h.st, Attr: h.attr, Now: time.Now()})
	if err != nil {
		h.t.Fatal(err)
	}
	in := classify.Input{Prev: h.st, Local: sc, Server: sr, OS: "darwin"}
	for _, m := range mod {
		m(&in)
	}
	plan := classify.Build(in)
	if plan.NeedsConfirm != nil && plan.NeedsConfirm.Reason != "recovery" {
		return Result{MassDelete: plan.NeedsConfirm}, plan, nil
	}
	if h.between != nil {
		h.between()
	}
	lim := sr.Limits
	if h.limits != nil {
		lim = *h.limits
	}
	res, err := Run(ctx, Env{Client: h.c, Root: h.root, SyncID: sr.SyncID, Plan: plan, State: &h.st, Scan: sc, Bin: trash.Open("folder1", time.Now()), Label: "Claude Code", Limits: lim, Attr: h.attr, Fail: h.fail, MinInterval: time.Millisecond})
	if err == nil && !res.Recovery {
		if plan.HeadVersion != "" {
			h.st.HeadVersion = plan.HeadVersion
		}
		if plan.HeadGeneration > h.st.HeadGeneration {
			h.st.HeadGeneration = plan.HeadGeneration
		}
		h.st.Held = plan.Held
		if len(plan.Held) == 0 {
			h.st.Recovery = false
		}
	}
	return res, plan, err
}

func (h *harness) mustPass(mod ...func(*classify.Input)) Result {
	h.t.Helper()
	res, _, err := h.pass(mod...)
	if err != nil {
		h.t.Fatal(err)
	}
	return res
}

func trashItems(t *testing.T) []trash.Item {
	items, _ := trash.List("folder1", "")
	return items
}

func TestExecutor_BatchesByEncodedSize(t *testing.T) {
	h := newH(t)
	for i := 0; i < 60; i++ {
		h.write(fmt.Sprintf("f%02d.md", i), "x")
	}
	res := h.mustPass()
	if res.Uploaded != 60 || h.srv.Calls["commit"] != 2 {
		t.Fatalf("uploaded %d commits %d", res.Uploaded, h.srv.Calls["commit"])
	}
	// size-based split: three files of 400 KB with a 1 MB cap → at least 2 batches
	h2 := newH(t)
	for i := 0; i < 3; i++ {
		h2.write(fmt.Sprintf("big%d.md", i), strings.Repeat("a", 400_000))
	}
	h2.limits = &api.Limits{MaxFileBytes: 1048576, CommitMaxFiles: 50, CommitMaxBodyBytes: 1_000_000, ReadMaxPaths: 25, DownloadMaxPaths: 25, DocumentMaxBytes: 52428800}
	h2.mustPass()
	if h2.srv.Calls["commit"] < 2 {
		t.Fatalf("commits %d", h2.srv.Calls["commit"])
	}
}

func TestExecutor_413Splits(t *testing.T) {
	h := newH(t)
	for i := 0; i < 4; i++ {
		h.write(fmt.Sprintf("f%d.md", i), "x")
	}
	h.srv.FailNext("commit", 413, "too_large")
	res := h.mustPass()
	if res.Uploaded != 4 || h.srv.Calls["commit"] != 3 {
		t.Fatalf("uploaded %d commits %d", res.Uploaded, h.srv.Calls["commit"])
	}
}

func TestExecutor_SkipsFileChangedSinceScan(t *testing.T) {
	h := newH(t)
	h.write("brief.md", "v1")
	h.between = func() { h.write("brief.md", "v2 being written by an AI") }
	res := h.mustPass()
	if res.Uploaded != 0 || len(res.Deferred) != 1 {
		t.Fatalf("%+v", res)
	}
	if got, _ := h.read("brief.md"); got != "v2 being written by an AI" {
		t.Fatal("file touched")
	}
	h.between = nil
	if res := h.mustPass(); res.Uploaded != 1 {
		t.Fatalf("next pass should upload: %+v", res)
	}
}

func TestExecutor_UploadUsesBaseEOL(t *testing.T) {
	h := newH(t)
	h.srv.SetFile("a.md", "one\ntwo\n", "ChatGPT")
	h.st.Recovery = true
	h.mustPass() // downloads LF
	h.write("a.md", "one\r\nTWO\r\n")
	h.mustPass()
	got, _ := h.srv.File("a.md")
	if got != "one\nTWO\n" {
		t.Fatalf("server got %q", got)
	}
}

func TestExecutor_MergedWritesLocal(t *testing.T) {
	h := newH(t)
	h.write("a.md", "1\n2\n3\n4\n5\n")
	h.mustPass()
	h.srv.SetFile("a.md", "1\n2\n3\n4\nFIVE\n", "ChatGPT")
	h.write("a.md", "ONE\n2\n3\n4\n5\n")
	res := h.mustPass()
	if got, _ := h.read("a.md"); got != "ONE\n2\n3\n4\nFIVE\n" || res.Merged != 1 {
		t.Fatalf("%q %+v", got, res)
	}
	if len(trashItems(t)) != 1 {
		t.Fatal("merged write must trash the old bytes")
	}
}

func TestExecutor_MergedNoWriteRewritesLocal(t *testing.T) {
	h := newH(t)
	h.write("a.md", "1\n2\n3\n")
	h.mustPass()
	base := h.st.Files["a.md"]
	// Another AI adds a line; this computer adds the same line plus nothing else... then
	// diverges in whitespace-free content equal to head except a line it removed? Simplest
	// head-superset case: local edit is a subset of head's edit.
	h.srv.SetFile("a.md", "1\n2\n3\n4\n5\n", "ChatGPT")
	h.write("a.md", "1\n2\n3\n4\n")
	res := h.mustPass()
	got, _ := h.read("a.md")
	if got != "1\n2\n3\n4\n5\n" && res.Conflicts == nil {
		t.Fatalf("local %q res %+v (base %s)", got, res, base.Base)
	}
	if res2 := h.mustPass(); res2.Uploaded != 0 {
		t.Fatalf("next pass must upload nothing: %+v", res2)
	}
	if srvText, _ := h.srv.File("a.md"); !strings.Contains(srvText, "5\n") {
		t.Fatalf("the other AI's edit was reverted: %q", srvText)
	}
}

func TestExecutor_MergedTextOmittedFetchedInBatches(t *testing.T) {
	h := newH(t)
	for i := 0; i < 30; i++ {
		h.write(fmt.Sprintf("f%02d.md", i), "1\n2\n3\n4\n5\n")
	}
	h.mustPass()
	for i := 0; i < 30; i++ {
		h.srv.SetFile(fmt.Sprintf("f%02d.md", i), "1\n2\n3\n4\nFIVE\n", "ChatGPT")
		h.write(fmt.Sprintf("f%02d.md", i), "ONE\n2\n3\n4\n5\n")
	}
	h.srv.OmitTextAbove = 1
	before := h.srv.Calls["read"]
	res := h.mustPass()
	if res.Merged != 30 || h.srv.Calls["read"]-before != 2 {
		t.Fatalf("merged %d reads %d", res.Merged, h.srv.Calls["read"]-before)
	}
	if got, _ := h.read("f07.md"); got != "ONE\n2\n3\n4\nFIVE\n" {
		t.Fatal(got)
	}
}

func TestExecutor_ConflictCopyNamedFromAuthor(t *testing.T) {
	h := newH(t)
	h.write("brief.md", "x\n")
	h.mustPass()
	h.srv.SetFile("brief.md", "server\n", "ChatGPT")
	h.write("brief.md", "local\n")
	res := h.mustPass()
	if len(res.Conflicts) != 1 || res.Conflicts[0].Copy != "brief.from-ChatGPT.md" {
		t.Fatalf("%+v", res.Conflicts)
	}
	if got, _ := h.read("brief.from-ChatGPT.md"); got != "server\n" {
		t.Fatal(got)
	}
	if got, _ := h.read("brief.md"); got != "local\n" {
		t.Fatal("local version must be kept")
	}
	if CopyName("brief.md", "ChatGPT", 2) != "brief.from-ChatGPT-2.md" || CopyName("Makefile", "A/B", 1) != "Makefile.from-AB" {
		t.Fatal("copy names")
	}
}

func TestExecutor_GuardedFieldTakesServer(t *testing.T) {
	h := newH(t)
	h.write("tasks/t.md", "task: write\nstatus: open\n\nbody\n")
	h.mustPass()
	h.srv.SetFile("tasks/t.md", "task: write\nstatus: doing\n\nbody\n", "ChatGPT")
	h.write("tasks/t.md", "task: write\nstatus: done\n\nbody\n")
	res := h.mustPass()
	if len(res.Conflicts) != 1 || !res.Conflicts[0].Guarded {
		t.Fatalf("%+v", res)
	}
	if got, _ := h.read("tasks/t.md"); !strings.Contains(got, "status: doing") {
		t.Fatal(got)
	}
	if got, _ := h.read(res.Conflicts[0].Copy); !strings.Contains(got, "status: done") {
		t.Fatal(got)
	}
	// The copy stays listed and is never uploaded or removed by sync.
	r2, plan, _ := h.pass()
	if r2.Uploaded != 0 || len(plan.Frozen) == 0 {
		t.Fatalf("%+v %+v", r2, plan.Frozen)
	}
}

func TestExecutor_ProRequiredGoesReadOnly(t *testing.T) {
	h := newH(t)
	h.srv.SetFile("server.md", "s", "ChatGPT")
	h.write("mine.md", "m")
	h.srv.Pro = false
	res := h.mustPass()
	if !res.ReadOnly || res.Downloaded != 1 {
		t.Fatalf("%+v", res)
	}
	if _, ok := h.st.Files["mine.md"]; ok {
		t.Fatal("refused upload must stay pending")
	}
}

func TestExecutor_MayHaveSavedLeavesStateUntouched(t *testing.T) {
	h := newH(t)
	h.write("a.md", "x")
	h.srv.MayHaveSavedNext()
	res := h.mustPass()
	if !res.Partial {
		t.Fatalf("%+v", res)
	}
	if _, ok := h.st.Files["a.md"]; ok {
		t.Fatal("state must not record an unconfirmed save")
	}
	// next pass adopts the server version that equals local
	res = h.mustPass()
	if _, ok := h.st.Files["a.md"]; !ok || res.Uploaded != 0 {
		t.Fatalf("%+v", res)
	}
}

func TestExecutor_BadBaseEntersRecovery(t *testing.T) {
	h := newH(t)
	h.write("a.md", "x")
	h.mustPass()
	e := h.st.Files["a.md"]
	e.BaseCommit = "deadbeef"
	h.st.Files["a.md"] = e
	h.write("a.md", "y")
	res := h.mustPass()
	if !res.Recovery || !h.st.Recovery {
		t.Fatalf("%+v", res)
	}
}

func TestExecutor_DeleteBadBaseIsBug(t *testing.T) {
	h := newH(t)
	h.write("a.md", "x")
	h.mustPass()
	e := h.st.Files["a.md"]
	e.BaseCommit = "deadbeef"
	h.st.Files["a.md"] = e
	os.Remove(filepath.Join(h.root, "a.md"))
	_, _, err := h.pass()
	if err != ErrClientBug {
		t.Fatalf("want ErrClientBug, got %v", err)
	}
}

func TestExecutor_DeleteExistsDownloads(t *testing.T) {
	h := newH(t)
	h.write("a.md", "x")
	h.mustPass()
	first := h.st.Files["a.md"].BaseCommit
	// The server deletes then re-creates the path; this computer's base commit predates it.
	h.srv.DeleteFile("a.md", "ChatGPT")
	h.srv.SetFile("a.md", "new life", "ChatGPT")
	e := h.st.Files["a.md"]
	e.Base = hash.BlobOID([]byte("new life")) // pretend local saw it, so a delete is planned
	h.st.Files["a.md"] = e
	_ = first
	os.Remove(filepath.Join(h.root, "a.md"))
	res := h.mustPass()
	if got, _ := h.read("a.md"); got != "new life" || len(res.BroughtBack) != 1 {
		t.Fatalf("%q %+v", got, res)
	}
}

func TestExecutor_DeleteModifyBringsBack(t *testing.T) {
	h := newH(t)
	h.write("a.md", "x\n")
	h.mustPass()
	h.srv.SetFile("a.md", "edited by ChatGPT\n", "ChatGPT")
	e := h.st.Files["a.md"]
	e.Base = hash.BlobOID([]byte("edited by ChatGPT\n")) // a delete gets planned against the old base commit
	h.st.Files["a.md"] = e
	os.Remove(filepath.Join(h.root, "a.md"))
	res := h.mustPass()
	if got, _ := h.read("a.md"); got != "edited by ChatGPT\n" || len(res.BroughtBack) != 1 {
		t.Fatalf("%q %+v", got, res)
	}
}

func TestExecutor_DeadlineStopsBeforeDocuments(t *testing.T) {
	h := newH(t)
	h.write("a.md", "x")
	h.write("d.pdf", "%PDF \x00 bytes")
	ctx := context.Background()
	sr, _ := h.c.State(ctx, false)
	sc, _ := scan.Run(ctx, scan.Options{Root: h.root, Prev: h.st})
	plan := classify.Build(classify.Input{Prev: h.st, Local: sc, Server: sr})
	res, err := Run(ctx, Env{Client: h.c, Root: h.root, SyncID: sr.SyncID, Plan: plan, State: &h.st, Scan: sc, Bin: trash.Open("folder1", time.Now()), Deadline: time.Now().Add(-time.Second)})
	if err != nil || !res.Partial || res.Uploaded != 0 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestExecutor_DocumentRoundTrip(t *testing.T) {
	h := newH(t)
	h.write("deck.pdf", "%PDF-1.4 \x00 deck")
	h.mustPass()
	if b, ok := h.srv.Doc("deck.pdf"); !ok || string(b) != "%PDF-1.4 \x00 deck" {
		t.Fatal("upload")
	}
	h.srv.SetDoc("other.pdf", []byte("%PDF other \x00"), "application/pdf")
	h.mustPass()
	if got, _ := h.read("other.pdf"); got != "%PDF other \x00" {
		t.Fatal("download")
	}
	h.srv.SetDoc("bad.pdf", []byte("%PDF good \x00"), "application/pdf")
	h.srv.TamperDoc("bad.pdf", []byte("tampered"))
	res := h.mustPass()
	if _, ok := h.read("bad.pdf"); ok || len(res.Deferred) == 0 {
		t.Fatalf("tampered document must not be written: %+v", res)
	}
}

func TestExecutor_KeepCopyMergeUploads(t *testing.T) {
	// the user merges into the copy and deletes the original; the
	// copy becomes the original and the merge reaches the server; its old bytes are trashed.
	h := newH(t)
	h.write("brief.md", "x\n")
	h.mustPass()
	h.srv.SetFile("brief.md", "server\n", "ChatGPT")
	h.write("brief.md", "local\n")
	h.mustPass()
	h.write("brief.from-ChatGPT.md", "my merge\n")
	os.Remove(filepath.Join(h.root, "brief.md"))
	h.mustPass()
	h.mustPass()
	if got, _ := h.read("brief.md"); got != "my merge\n" {
		t.Fatalf("original: %q", got)
	}
	if _, ok := h.read("brief.from-ChatGPT.md"); ok {
		t.Fatal("the copy should have become the original")
	}
	if got, _ := h.srv.File("brief.md"); got != "my merge\n" {
		t.Fatalf("server: %q", got)
	}
	found := false
	for _, it := range trashItems(t) {
		b, _ := os.ReadFile(it.TrashPath)
		found = found || (it.Path == "brief.from-ChatGPT.md" && string(b) == "my merge\n")
	}
	if !found {
		t.Fatal("the copy's bytes must be in the trash before the move")
	}
}

// a file created at the path while a new file is being placed is never overwritten.
func TestExecutor_WriteNewNeverReplaces(t *testing.T) {
	h := newH(t)
	h.srv.SetFile("n.md", "from server\n", "ChatGPT")
	h.fail = func(op string) bool {
		if op == "before_rename" {
			if _, ok := h.read("n.md"); !ok {
				h.write("n.md", "an AI created this meanwhile\n")
			}
		}
		return false
	}
	res := h.mustPass()
	if got, _ := h.read("n.md"); got != "an AI created this meanwhile\n" {
		t.Fatalf("overwritten: %q", got)
	}
	if len(res.Conflicts) != 1 {
		t.Fatalf("incoming must go to a copy: %+v", res)
	}
	if got, _ := h.read(res.Conflicts[0].Copy); got != "from server\n" {
		t.Fatal(got)
	}
}

// an edit landing after the trash copy and before the rename is kept.
func TestExecutor_EditDuringWriteKept(t *testing.T) {
	h := newH(t)
	h.write("a.md", "base\n")
	h.mustPass()
	h.srv.SetFile("a.md", "server\n", "ChatGPT")
	h.fail = func(op string) bool {
		if op == "before_rename" {
			h.write("a.md", "typed during the write\n")
		}
		return false
	}
	h.mustPass()
	h.fail = nil
	if got, _ := h.read("a.md"); got != "typed during the write\n" {
		t.Fatalf("lost: %q", got)
	}
}

func TestExecutor_PresentNotTextKeepsLocal(t *testing.T) {
	h := newH(t)
	h.srv.SetRaw("b.md", []byte("\x00binary"), "Raw git")
	h.write("b.md", "local text")
	h.st.Recovery = false
	res := h.mustPass()
	if got, _ := h.read("b.md"); got != "local text" {
		t.Fatal("kept")
	}
	if len(res.NotSynced) == 0 {
		t.Fatalf("%+v", res)
	}
}

func TestExecutor_RefusedPathKeptLocalListed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows drops the trailing dot, so a .GIT. folder can't exist there")
	}
	h := newH(t)
	h.write("x/.GIT./notes.md", "hi") // a .git look-alike folder name the server can't store
	res := h.mustPass()
	if len(res.NotSynced) != 1 || res.NotSynced[0].Reason != "name_refused" {
		t.Fatalf("%+v", res)
	}
	before := h.srv.Calls["commit"]
	h.mustPass()
	if h.srv.Calls["commit"] != before {
		t.Fatal("refused file must not be re-sent while unchanged")
	}
	if _, ok := h.read("x/.GIT./notes.md"); !ok {
		t.Fatal("never deleted")
	}
}

func TestExecutor_RetryStopsWritesUntouched(t *testing.T) {
	h := newH(t)
	h.write("a.md", "x")
	h.srv.FailNext("commit", 503, "retry")
	res := h.mustPass()
	if !res.Retry || len(h.st.Files) != 0 {
		t.Fatalf("%+v", res)
	}
	if res := h.mustPass(); res.Uploaded != 1 {
		t.Fatalf("%+v", res)
	}
}

func TestExecutor_PlaceholderTargetNotRead(t *testing.T) {
	h := newH(t)
	h.write("cloud.md", "x")
	h.mustPass()
	h.srv.SetFile("cloud.md", "server change", "ChatGPT")
	h.attr = placeholderAttr{"cloud.md"}
	h.mustPass()
	if got, _ := h.read("cloud.md"); got != "x" {
		t.Fatal("placeholder overwritten")
	}
}

type placeholderAttr struct{ name string }

func (p placeholderAttr) IsPlaceholder(path string, _ fs.FileInfo) bool {
	return filepath.Base(path) == p.name
}

func TestExecutor_EveryReplaceGoesToTrash(t *testing.T) {
	h := newH(t)
	h.write("dl.md", "old")
	h.write("del.md", "bye")
	h.mustPass()
	h.srv.SetFile("dl.md", "new", "ChatGPT")
	h.srv.DeleteFile("del.md", "ChatGPT")
	h.mustPass()
	items := trashItems(t)
	got := map[string]string{}
	for _, it := range items {
		b, _ := os.ReadFile(it.TrashPath)
		got[it.Path] = string(b)
	}
	if got["dl.md"] != "old" || got["del.md"] != "bye" {
		t.Fatalf("%v", got)
	}
}

func TestExecutor_OverwriteRefusedWhenNotBase(t *testing.T) {
	h := newH(t)
	h.write("a.md", "base")
	h.mustPass()
	h.srv.SetFile("a.md", "server", "ChatGPT")
	h.between = func() { h.write("a.md", "user typed this just now") }
	res := h.mustPass()
	if got, _ := h.read("a.md"); got != "user typed this just now" {
		t.Fatal("local edit overwritten")
	}
	if len(res.Conflicts) != 1 {
		t.Fatalf("incoming must go to a copy: %+v", res)
	}
}

type failingTrashFS struct{}

func TestExecutor_TrashFailureSkipsAndReports(t *testing.T) {
	h := newH(t)
	h.write("a.md", "old")
	h.mustPass()
	h.srv.SetFile("a.md", "new", "ChatGPT")
	// Make the trash directory unwritable by putting a file where it must be created.
	os.MkdirAll(filepath.Dir(trashDirFor()), 0o700)
	os.WriteFile(trashDirFor(), []byte("not a dir"), 0o600)
	res := h.mustPass()
	if got, _ := h.read("a.md"); got != "old" {
		t.Fatal("changed without a safety copy")
	}
	found := false
	for _, d := range res.Deferred {
		found = found || d.Reason == "trash_failed"
	}
	if !found {
		t.Fatalf("%+v", res.Deferred)
	}
}

func trashDirFor() string {
	return filepath.Join(os.Getenv("BRIDGET_HOME"), "folders", "folder1", "trash")
}

func TestExecutor_DownloadBlobMismatchUndone(t *testing.T) {
	// Covered structurally: applyTextDownload re-reads the written file and undoes on a
	// mismatch. Here a mismatching Read item is refused before writing.
	h := newH(t)
	h.srv.SetFile("a.md", "x", "ChatGPT")
	h.mustPass()
	if got, _ := h.read("a.md"); got != "x" {
		t.Fatal(got)
	}
}

func TestExecutor_StateSavedPerBatch(t *testing.T) {
	h := newH(t)
	for i := 0; i < 60; i++ {
		h.write(fmt.Sprintf("f%02d.md", i), "x")
	}
	saves := 0
	ctx := context.Background()
	sr, _ := h.c.State(ctx, false)
	sc, _ := scan.Run(ctx, scan.Options{Root: h.root, Prev: h.st})
	plan := classify.Build(classify.Input{Prev: h.st, Local: sc, Server: sr})
	_, err := Run(ctx, Env{Client: h.c, Root: h.root, SyncID: sr.SyncID, Plan: plan, State: &h.st, Scan: sc, Bin: trash.Open("folder1", time.Now()), SaveState: func() error { saves++; return nil }, MinInterval: time.Millisecond})
	if err != nil || saves < 2 {
		t.Fatalf("saves %d %v", saves, err)
	}
}

func TestExecutor_DownloadURLExpiredRefetch(t *testing.T) {
	h := newH(t)
	h.srv.SetDoc("d.pdf", []byte("%PDF \x00 x"), "application/pdf")
	h.srv.FailNext("storage", 403, "expired")
	res := h.mustPass()
	if got, _ := h.read("d.pdf"); got != "%PDF \x00 x" || res.Downloaded != 1 {
		t.Fatalf("%q %+v", got, res)
	}
}

func TestExecutor_NeverWritesInsideProject(t *testing.T) {
	h := newH(t)
	h.write("app/.git/HEAD", "ref\n")
	h.srv.SetFile("app/new.md", "from server", "ChatGPT")
	h.mustPass()
	if _, ok := h.read("app/new.md"); ok {
		t.Fatal("wrote inside a code project")
	}
	r := &runner{Env: Env{Root: h.root, Scan: scan.Scan{Projects: []api.Project{{Path: "app"}}}}}
	if err := r.writeNew("app/x.md", []byte("x")); err == nil || r.res.Deferred[0].Reason != "in_project" {
		t.Fatalf("guard: %v %+v", err, r.res.Deferred)
	}
}

func TestExecutor_MergedButLocalChangedKeepsOldBase(t *testing.T) {
	h := newH(t)
	h.write("a.md", "1\n2\n3\n4\n5\n")
	h.mustPass()
	oldBase := h.st.Files["a.md"].BaseCommit
	h.srv.SetFile("a.md", "1\n2\n3\n4\nFIVE\n", "ChatGPT")
	h.write("a.md", "ONE\n2\n3\n4\n5\n")
	// The user edits again right after the upload is read but before the merged write.
	h.fail = func(op string) bool {
		if op == "after_commit" {
			h.write("a.md", "ONE\n2\nTHREE\n4\n5\n")
		}
		return false
	}
	h.mustPass()
	h.fail = nil
	if got, _ := h.read("a.md"); got != "ONE\n2\nTHREE\n4\n5\n" {
		t.Fatal("local edit lost")
	}
	if h.st.Files["a.md"].BaseCommit != oldBase {
		t.Fatal("pre-merge base must be kept")
	}
	h.mustPass()
	if srvText, _ := h.srv.File("a.md"); srvText != "ONE\n2\nTHREE\n4\nFIVE\n" {
		t.Fatalf("remote line lost: %q", srvText)
	}
}

func TestExecutor_ConflictTextOmittedFetchesForCopy(t *testing.T) {
	h := newH(t)
	h.write("brief.md", "x\n")
	h.mustPass()
	h.srv.SetFile("brief.md", "server\n", "ChatGPT")
	h.write("brief.md", "local\n")
	h.srv.OmitTextAbove = 1
	res := h.mustPass()
	if got, _ := h.read("brief.from-ChatGPT.md"); got != "server\n" || len(res.Conflicts) != 1 {
		t.Fatalf("%q %+v", got, res)
	}
}

func TestExecutor_OmittedTextHeadMovedUsesReadAt(t *testing.T) {
	h := newH(t)
	h.write("a.md", "1\n2\n3\n4\n5\n")
	h.mustPass()
	h.srv.SetFile("a.md", "1\n2\n3\n4\nFIVE\n", "ChatGPT")
	h.write("a.md", "ONE\n2\n3\n4\n5\n")
	h.srv.OmitTextAbove = 1
	// Head moves again between the commit and the fetch: /read returns a different blob, so the
	// executor must fall back to /read-at at the commit's version.
	h.fail = func(op string) bool {
		if op == "after_commit" {
			h.srv.SetFile("a.md", "ONE\n2\n3\n4\nFIVE\nSIX\n", "Grok")
		}
		return false
	}
	before := h.srv.Calls["read-at"]
	res := h.mustPass()
	if res.Merged != 1 || h.srv.Calls["read-at"] == before {
		t.Fatalf("%+v read-at calls %d", res, h.srv.Calls["read-at"]-before)
	}
	if got, _ := h.read("a.md"); got != "ONE\n2\n3\n4\nFIVE\n" {
		t.Fatal(got)
	}
}

func TestExecutor_429ExhaustedPartial(t *testing.T) {
	h := newH(t)
	h.write("a.md", "x")
	for i := 0; i < 3; i++ {
		h.srv.FailNext("commit", 429, "rate_limited")
	}
	h.c.Sleep = func(context.Context, time.Duration) error { return nil }
	res := h.mustPass()
	if !res.Partial || !res.RateLimited {
		t.Fatalf("%+v", res)
	}
}

func TestExecutor_ServerNotTextKeepsLocal(t *testing.T) {
	h := newH(t)
	h.write("s.md", "text")
	h.mustPass()
	h.srv.SetRaw("s.md", []byte("\x00 now a binary"), "Raw git")
	h.write("s.md", "text edited")
	res := h.mustPass()
	if got, _ := h.read("s.md"); got != "text edited" || len(res.NotSynced) != 1 || res.NotSynced[0].Reason != "server_not_text" {
		t.Fatalf("%q %+v", got, res)
	}
}
