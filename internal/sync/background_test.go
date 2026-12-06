package sync

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/classify"
	"github.com/aiblewmymind/bridget-cli/internal/scan"
	"github.com/aiblewmymind/bridget-cli/internal/state"
	"github.com/aiblewmymind/bridget-cli/internal/trash"
)

// Background mode.

var t0 = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

func bg(o *Options) { o.Background = true; o.Now = func() time.Time { return t0 } }

func bgAt(d time.Duration) func(*Options) {
	return func(o *Options) { o.Background = true; o.Now = func() time.Time { return t0.Add(d) } }
}

const pdf = "%PDF base \x00"

func (e *env) remove(rel string) {
	if err := os.Remove(filepath.Join(e.root, filepath.FromSlash(rel))); err != nil {
		e.t.Fatal(err)
	}
}

func holdPaths(st state.State, dir string) []string {
	var out []string
	for _, h := range st.BgHolds {
		if h.Dir == dir {
			out = append(out, h.Path)
		}
	}
	return out
}

func TestBackground_RemovedDocumentHeldTextStillUploads(t *testing.T) {
	e := newEnv(t)
	e.write("a.md", "a")
	e.write("d.pdf", pdf)
	e.setup()
	e.remove("d.pdf")
	e.write("new.md", "new")
	r := e.mustPass(bg)
	if _, ok := e.srv.Doc("d.pdf"); !ok {
		t.Fatal("a document must never be deleted in the background")
	}
	if _, ok := e.srv.File("new.md"); !ok {
		t.Fatal("the rest of the plan must still run")
	}
	st := e.state()
	if len(st.BgHolds) != 1 || st.BgHolds[0].Path != "d.pdf" || st.BgHolds[0].Dir != "to_server" || !st.BgHolds[0].Doc || !st.BgHolds[0].Since.Equal(t0) {
		t.Fatalf("%+v", st.BgHolds)
	}
	c := r.Conditions
	if c == nil || c.DocumentsHeld == nil || c.DocumentsHeld.Total != 1 || !reflect.DeepEqual(c.DocumentsHeld.Paths, []string{"d.pdf"}) ||
		c.DocumentsHeld.Until != t0.Add(HoldDays*24*time.Hour).Format(time.RFC3339) || c.DeletesHeld != nil {
		t.Fatalf("%+v", c)
	}
	if r.NeedsConfirm != nil {
		t.Fatal("background never asks")
	}
}

func TestBackground_DeleteBudget(t *testing.T) {
	e := newEnv(t)
	e.srv.GuardLimit = 20
	for i := 0; i < 30; i++ {
		e.write(fmt.Sprintf("f%02d.md", i), fmt.Sprintf("file %d", i))
	}
	e.setup()
	for i := 0; i < 25; i++ {
		e.remove(fmt.Sprintf("f%02d.md", i))
	}
	r := e.mustPass(bg)
	if r.Exec.Deleted != 20 || len(e.srv.Files()) != 10 {
		t.Fatalf("deleted %d, server has %d", r.Exec.Deleted, len(e.srv.Files()))
	}
	st := e.state()
	if len(holdPaths(st, "to_server")) != 5 || len(st.BgDeletes) != 20 {
		t.Fatalf("holds %v deletes %d", st.BgHolds, len(st.BgDeletes))
	}
	// Budget holds release themselves once the window has room, so nothing asks the user
	// about them.
	if r.Conditions.DeletesHeld != nil {
		t.Fatalf("budget holds are not deletes_held: %+v", r.Conditions.DeletesHeld)
	}
	r = e.mustPass(bgAt(time.Hour))
	if r.Exec.Deleted != 0 || len(e.srv.Files()) != 10 || len(holdPaths(e.state(), "to_server")) != 5 {
		t.Fatalf("second pass deleted %d", r.Exec.Deleted)
	}
}

func setupServerMassDelete(t *testing.T) *env {
	e := newEnv(t)
	e.srv.GuardLimit = 2
	for _, p := range []string{"a.md", "b.md", "c.md", "d.md", "e.md"} {
		e.write(p, "content of "+p)
	}
	e.setup()
	for _, p := range []string{"a.md", "b.md", "c.md"} {
		e.srv.DeleteFile(p, "ChatGPT")
	}
	r := e.mustPass(bg)
	if r.Exec.LocalDeleted != 0 {
		t.Fatal("a mass delete from the server must be held locally")
	}
	if got := holdPaths(e.state(), "to_local"); !reflect.DeepEqual(got, []string{"a.md", "b.md", "c.md"}) {
		t.Fatalf("%v", got)
	}
	if r.Conditions.RemovalsHeld == nil || r.Conditions.RemovalsHeld.Total != 3 {
		t.Fatalf("%+v", r.Conditions)
	}
	return e
}

// Review Focus 2: a held local delete is never re-uploaded as a re-add.
func TestBackground_ServerMassDeleteHeldNotReuploaded(t *testing.T) {
	e := setupServerMassDelete(t)
	r := e.mustPass(bgAt(time.Hour))
	if r.Exec.Uploaded != 0 || len(r.Exec.Readded) != 0 {
		t.Fatalf("re-uploaded: %+v", r.Exec)
	}
	if _, ok := e.srv.File("a.md"); ok {
		t.Fatal("re-added on the server")
	}
	if _, ok := e.read("a.md"); !ok {
		t.Fatal("the held file must stay in the folder")
	}
	if len(holdPaths(e.state(), "to_local")) != 3 {
		t.Fatal("holds kept")
	}
}

func TestBackground_EditedLocalHoldIsReadded(t *testing.T) {
	e := setupServerMassDelete(t)
	e.write("b.md", "the user kept working on this one")
	r := e.mustPass(bgAt(time.Hour))
	if r.Exec.Uploaded != 1 || !reflect.DeepEqual(r.Exec.Readded, []string{"b.md"}) {
		t.Fatalf("%+v", r.Exec)
	}
	if got, _ := e.srv.File("b.md"); got != "the user kept working on this one" {
		t.Fatal(got)
	}
	if got := holdPaths(e.state(), "to_local"); !reflect.DeepEqual(got, []string{"a.md", "c.md"}) {
		t.Fatalf("%v", got)
	}
}

func TestBackground_ExpiredLocalHoldAppliedToTrash(t *testing.T) {
	e := setupServerMassDelete(t)
	r := e.mustPass(bgAt(8 * 24 * time.Hour))
	if r.Exec.LocalDeleted != 3 {
		t.Fatalf("%+v", r.Exec)
	}
	for _, p := range []string{"a.md", "b.md", "c.md"} {
		if _, ok := e.read(p); ok {
			t.Fatalf("%s still in the folder", p)
		}
		if items, _ := trash.List(e.cfg.FolderID, p); len(items) == 0 {
			t.Fatalf("%s not in the local trash", p)
		}
	}
	st := e.state()
	if len(st.BgHolds) != 0 || len(st.BgExpired) != 0 || r.Conditions.RemovalsHeld != nil {
		t.Fatalf("%+v %+v", st.BgHolds, st.BgExpired)
	}
}

func TestBackground_PutBackClearsHold(t *testing.T) {
	e := newEnv(t)
	e.srv.GuardLimit = 1
	for _, p := range []string{"a.md", "b.md", "c.md"} {
		e.write(p, "content of "+p)
	}
	e.setup()
	e.remove("b.md")
	e.remove("c.md")
	r := e.mustPass(bg)
	if r.Exec.Deleted != 1 || !reflect.DeepEqual(holdPaths(e.state(), "to_server"), []string{"c.md"}) {
		t.Fatalf("%+v %+v", r.Exec, e.state().BgHolds)
	}
	e.write("c.md", "content of c.md")
	r = e.mustPass(bgAt(time.Hour))
	if r.Exec.Uploaded != 0 || r.Exec.Deleted != 0 || len(e.state().BgHolds) != 0 {
		t.Fatalf("%+v %+v", r.Exec, e.state().BgHolds)
	}
	if _, ok := e.state().Files["c.md"]; !ok {
		t.Fatal("c.md must stay in sync")
	}
	if got, _ := e.srv.File("c.md"); got != "content of c.md" {
		t.Fatal(got)
	}
	if r.Conditions.DeletesHeld != nil {
		t.Fatal("no holds left")
	}
}

func TestBackground_RecoveryPausesAndChangesNothing(t *testing.T) {
	e := newEnv(t)
	e.srv.SetFile("brief.md", "hello\n", "ChatGPT")
	e.write("mine.md", "local")
	r := e.mustPass(bg)
	if r.Conditions == nil || r.Conditions.SyncPaused == nil || r.Conditions.SyncPaused.Reason != "recovery" {
		t.Fatalf("%+v", r.Conditions)
	}
	if _, ok := e.read("brief.md"); ok {
		t.Fatal("a paused pass must change nothing locally")
	}
	if _, ok := e.srv.File("mine.md"); ok || e.srv.Calls["commit"] != 0 {
		t.Fatal("a paused pass must change nothing on the server")
	}
}

func TestBackground_KindChangeDeleteNeverTrimmed(t *testing.T) {
	e := newEnv(t)
	e.srv.GuardLimit = 1
	e.srv.DocTypes = &api.DocumentTypes{Extensions: scan.DefaultDocExtensions, CSVMinBytes: 10}
	e.write("data.csv", "a,b\n")
	e.write("x.md", "x")
	e.write("y.md", "y")
	e.setup()
	st := e.state()
	st.BgDeletes = []time.Time{t0.Add(-time.Hour)} // the budget is used up
	saveState(t, e, st)
	e.write("data.csv", "a,b\n1,2\n3,4\n5,6\n7,8\n9,10\n")
	e.remove("x.md")
	r := e.mustPass(bg)
	if _, ok := e.srv.File("data.csv"); ok {
		t.Fatal("the kind-change delete must run")
	}
	if _, ok := e.srv.Doc("data.csv"); !ok {
		t.Fatalf("the document half of the kind change must upload: %+v", r.Exec)
	}
	if _, ok := e.srv.File("x.md"); !ok {
		t.Fatal("x.md is over budget and must be held")
	}
	if !reflect.DeepEqual(holdPaths(e.state(), "to_server"), []string{"x.md"}) {
		t.Fatalf("%+v", e.state().BgHolds)
	}
}

func TestBackground_ExpiredServerHoldDownloadsBack(t *testing.T) {
	e := newEnv(t)
	e.write("a.md", "a")
	e.write("d.pdf", pdf)
	e.setup()
	e.remove("d.pdf")
	e.mustPass(bg)
	r := e.mustPass(bgAt(8 * 24 * time.Hour))
	if got, ok := e.read("d.pdf"); !ok || got != pdf {
		t.Fatalf("not downloaded back: %+v", r.Exec)
	}
	if len(e.state().BgHolds) != 0 || r.Conditions.DocumentsHeld != nil {
		t.Fatalf("%+v", e.state().BgHolds)
	}
}

func TestBackground_ServerDeleteClearsHold(t *testing.T) {
	e := newEnv(t)
	e.write("a.md", "a")
	e.write("d.pdf", pdf)
	e.setup()
	e.remove("d.pdf")
	e.mustPass(bg)
	e.srv.DeleteDoc("d.pdf") // the AI removed it with save_file
	r := e.mustPass(bgAt(time.Hour))
	st := e.state()
	if len(st.BgHolds) != 0 || r.Conditions.DocumentsHeld != nil {
		t.Fatalf("%+v", st.BgHolds)
	}
	if _, ok := st.Files["d.pdf"]; ok {
		t.Fatal("the entry must be forgotten")
	}
}

// Review Focus 1: an emptied folder reports folder_missing and changes nothing on the server.
func TestBackground_EmptiedRootChangesNothing(t *testing.T) {
	e := newEnv(t)
	e.write("a.md", "a")
	e.write("b.md", "b")
	e.write("d.pdf", pdf)
	e.setup()
	before := e.state()
	e.remove("a.md")
	e.remove("b.md")
	e.remove("d.pdf")
	calls := map[string]int{}
	for k, v := range e.srv.Calls {
		calls[k] = v
	}
	r := e.mustPass(bg)
	if r.Conditions == nil || r.Conditions.FolderMissing == nil || r.Conditions.FolderMissing.Reason != "emptied" {
		t.Fatalf("%+v", r.Conditions)
	}
	for k, v := range e.srv.Calls {
		want := calls[k]
		if k == "folder-claim" || k == "state" {
			want++
		}
		if v != want {
			t.Fatalf("%s called %d times, want %d", k, v, want)
		}
	}
	if len(e.srv.Files()) != 2 {
		t.Fatal("server files changed")
	}
	if !reflect.DeepEqual(e.state(), before) {
		t.Fatal("state changed")
	}
}

type namePlaceholder string

func (n namePlaceholder) IsPlaceholder(p string, _ fs.FileInfo) bool {
	return filepath.Base(p) == string(n)
}

func TestBackground_PlaceholderReportsIcloudSkipped(t *testing.T) {
	e := newEnv(t)
	e.write("a.md", "a")
	e.setup()
	e.write("big.pdf", pdf)
	r := e.mustPass(bg, func(o *Options) { o.Attr = namePlaceholder("big.pdf") })
	c := r.Conditions
	if c == nil || c.IcloudSkipped == nil || c.IcloudSkipped.Total != 1 || !reflect.DeepEqual(c.IcloudSkipped.Paths, []string{"big.pdf"}) {
		t.Fatalf("%+v", c)
	}
}

func TestBackground_FolderChecksReportFolderMissing(t *testing.T) {
	e := newEnv(t)
	e.setup()
	os.WriteFile(filepath.Join(e.root, ".amplifiers-folder-id"), []byte("another folder"), 0o644)
	r, err := e.pass(bg)
	if !errors.Is(err, ErrFolderMismatch) || r.Conditions == nil || r.Conditions.FolderMissing == nil || r.Conditions.FolderMissing.Reason != "mismatch" {
		t.Fatalf("%v %+v", err, r.Conditions)
	}
	r, _ = e.pass(bg, func(o *Options) { o.Attr = idPlaceholder{} })
	if r.Conditions == nil || r.Conditions.FolderMissing == nil || r.Conditions.FolderMissing.Reason != "offline" {
		t.Fatalf("%+v", r.Conditions)
	}
	os.RemoveAll(e.root)
	r, _ = e.pass(bg)
	if r.Conditions == nil || r.Conditions.FolderMissing == nil || r.Conditions.FolderMissing.Reason != "missing" {
		t.Fatalf("%+v", r.Conditions)
	}
}

func TestBackground_StorageFullKeepsText(t *testing.T) {
	e := newEnv(t)
	e.write("a.md", "a")
	e.setup()
	e.srv.QuotaFull = true
	e.write("new.md", "new")
	e.write("d.pdf", pdf)
	r := e.mustPass(bg)
	if _, ok := e.srv.File("new.md"); !ok {
		t.Fatal("text must still be committed")
	}
	if r.Conditions == nil || r.Conditions.StorageFull == nil || !e.state().StorageFullAt.Equal(t0) {
		t.Fatalf("%+v", r.Conditions)
	}
	reserves := e.srv.Calls["documents/reserve"]
	r = e.mustPass(bgAt(time.Hour))
	if e.srv.Calls["documents/reserve"] != reserves || r.Conditions.StorageFull == nil {
		t.Fatal("document uploads must wait a day after storage_full")
	}
	e.srv.QuotaFull = false
	r = e.mustPass(bgAt(25 * time.Hour))
	if _, ok := e.srv.Doc("d.pdf"); !ok || r.Conditions.StorageFull != nil {
		t.Fatalf("retry after a day: %+v", r.Conditions)
	}
}

func TestBackground_OkIsEmptyConditions(t *testing.T) {
	e := newEnv(t)
	e.write("a.md", "a")
	e.setup()
	r := e.mustPass(bg)
	if r.Conditions == nil || !reflect.DeepEqual(*r.Conditions, api.Conditions{}) {
		t.Fatalf("%+v", r.Conditions)
	}
	if r := e.mustPass(); r.Conditions != nil {
		t.Fatal("foreground passes report no conditions")
	}
}

func TestForeground_AllowDeletesClearsResolvedHolds(t *testing.T) {
	e := newEnv(t)
	e.write("a.md", "a")
	e.write("d.pdf", pdf)
	e.setup()
	e.remove("d.pdf")
	e.mustPass(bg)
	e.mustPass(func(o *Options) { o.AllowDeletes = true })
	if _, ok := e.srv.Doc("d.pdf"); ok {
		t.Fatal("a foreground --allow-deletes pass deletes it")
	}
	if len(e.state().BgHolds) != 0 {
		t.Fatalf("%+v", e.state().BgHolds)
	}
}

// ---------- pure functions ----------

func TestHoldBackground_Pure(t *testing.T) {
	now := t0
	p := classify.Plan{
		TextDeletes: []classify.TextDelete{{Path: "k.csv", KindChange: true}, {Path: "a.md"}, {Path: "b.md"}, {Path: "c.md"}},
		DocDeletes:  []classify.DocDelete{{Path: "d.pdf"}, {Path: "e.docx", KindChange: true}},
		TextUploads: []classify.TextUpload{{Path: "e.docx", Replacing: true}},
		DocUploads:  []classify.DocUpload{{Path: "k.csv"}},
	}
	p.ServerDeleteCount = 6
	p.NeedsConfirm = &classify.Confirm{Reason: "mass_delete", Deletes: 6, Limit: 4}
	st := &state.State{BgDeletes: []time.Time{now.Add(-25 * time.Hour), now.Add(-time.Hour)}}
	out, holds := holdBackground(p, st, 4, now)
	// Budget: 4 − 1 (within 24 h) = 3, but the two kind changes also count toward the
	// server's per-pass limit, so 2 non-kind text deletes run; kind changes always stay.
	if len(out.TextDeletes) != 3 || out.TextDeletes[2].Path != "b.md" || len(out.DocDeletes) != 1 || !out.DocDeletes[0].KindChange {
		t.Fatalf("%+v %+v", out.TextDeletes, out.DocDeletes)
	}
	if len(holds) != 2 || holds[0] != (state.Hold{Path: "d.pdf", Dir: "to_server", Doc: true, Since: now}) || holds[1] != (state.Hold{Path: "c.md", Dir: "to_server", Budget: true, Since: now}) {
		t.Fatalf("%+v", holds)
	}
	if out.NeedsConfirm != nil {
		t.Fatal("cleared")
	}
	// Over the budget.
	st.BgDeletes = []time.Time{now.Add(-time.Hour), now.Add(-2 * time.Hour), now.Add(-3 * time.Hour)}
	out, holds = holdBackground(p, st, 4, now)
	if len(out.TextDeletes) != 2 || out.TextDeletes[1].Path != "a.md" || len(holds) != 3 {
		t.Fatalf("%+v %+v", out.TextDeletes, holds)
	}
	// A truncated head: every server delete is held (kind-change pairs wait, unheld).
	p.Truncated = true
	st.BgDeletes = nil
	out, holds = holdBackground(p, st, 4, now)
	if len(out.TextDeletes)+len(out.DocDeletes) != 0 || len(out.TextUploads) != 0 || len(out.DocUploads) != 0 || len(holds) != 4 {
		t.Fatalf("%+v %+v", out, holds)
	}
	if !reflect.DeepEqual(out.Frozen, []classify.Skipped{{Path: "e.docx", Reason: "kind_change_waiting"}, {Path: "k.csv", Reason: "kind_change_waiting"}}) {
		t.Fatalf("%+v", out.Frozen)
	}
	// A local mass delete: all but the expired ones are held; recovery stays.
	lp := classify.Plan{LocalDeletes: []string{"x", "y", "z"}, NeedsConfirm: &classify.Confirm{Reason: "local_mass_delete"}}
	st = &state.State{BgExpired: []string{"y"}}
	out, holds = holdBackground(lp, st, 1, now)
	if !reflect.DeepEqual(out.LocalDeletes, []string{"y"}) || len(holds) != 2 || holds[0].Dir != "to_local" || out.NeedsConfirm != nil {
		t.Fatalf("%+v %+v", out, holds)
	}
	rp := classify.Plan{NeedsConfirm: &classify.Confirm{Reason: "recovery", Held: 2}}
	if out, _ := holdBackground(rp, &state.State{}, 1, now); out.NeedsConfirm == nil || out.NeedsConfirm.Reason != "recovery" {
		t.Fatal("recovery stays")
	}
}

func TestExpireHolds_Pure(t *testing.T) {
	now := t0
	old := now.Add(-8 * 24 * time.Hour)
	st := &state.State{Files: map[string]state.Entry{"srv-old.md": {}, "loc-old.md": {}}, BgHolds: []state.Hold{
		{Path: "srv-gone.md", Dir: "to_server", Since: now},  // the server dropped it
		{Path: "srv-back.md", Dir: "to_server", Since: now},  // back in the folder
		{Path: "srv-old.md", Dir: "to_server", Since: old},   // expired: entry dropped
		{Path: "srv-keep.md", Dir: "to_server", Since: now},  // kept
		{Path: "loc-again.md", Dir: "to_local", Since: now},  // the server has it again
		{Path: "loc-gone.md", Dir: "to_local", Since: now},   // gone locally
		{Path: "loc-edited.md", Dir: "to_local", Since: now}, // edited locally
		{Path: "loc-old.md", Dir: "to_local", Since: old},    // expired: applied this pass
		{Path: "loc-keep.md", Dir: "to_local", Since: now},   // kept
	}}
	sr := api.StateResp{Files: []api.FileEntry{{Path: "srv-back.md"}, {Path: "srv-old.md"}, {Path: "srv-keep.md"}, {Path: "loc-again.md"}}}
	local := func(p string) (bool, bool) {
		switch p {
		case "srv-back.md", "loc-again.md", "loc-old.md", "loc-keep.md":
			return true, false
		case "loc-edited.md":
			return true, true
		}
		return false, false
	}
	expireHolds(st, sr, local, now)
	var kept []string
	for _, h := range st.BgHolds {
		kept = append(kept, h.Path)
	}
	if !reflect.DeepEqual(kept, []string{"srv-keep.md", "loc-keep.md"}) {
		t.Fatalf("%v", kept)
	}
	if _, ok := st.Files["srv-old.md"]; ok {
		t.Fatal("an expired to_server hold drops its entry so the file downloads back")
	}
	if !reflect.DeepEqual(st.BgExpired, []string{"loc-old.md"}) {
		t.Fatalf("%v", st.BgExpired)
	}
}

// ---------- fix round 1 ----------

// Budget holds are released once the rolling 24 h window has room.
func TestBackground_BudgetHoldsReleasedAfterWindow(t *testing.T) {
	e := newEnv(t)
	e.srv.GuardLimit = 20
	for i := 0; i < 30; i++ {
		e.write(fmt.Sprintf("f%02d.md", i), fmt.Sprintf("file %d", i))
	}
	e.setup()
	for i := 0; i < 25; i++ {
		e.remove(fmt.Sprintf("f%02d.md", i))
	}
	r := e.mustPass(bg)
	if r.Exec.Deleted != 20 || len(holdPaths(e.state(), "to_server")) != 5 {
		t.Fatalf("%+v", r.Exec)
	}
	for _, h := range e.state().BgHolds {
		if !h.Budget {
			t.Fatalf("over-budget hold not marked: %+v", h)
		}
	}
	r = e.mustPass(bgAt(25 * time.Hour))
	if r.Exec.Deleted != 5 || len(e.srv.Files()) != 5 || len(e.state().BgHolds) != 0 || r.Conditions.DeletesHeld != nil {
		t.Fatalf("deleted %d, holds %+v", r.Exec.Deleted, e.state().BgHolds)
	}
}

// A server 409 mass_delete in the background turns the deletes that didn't run into holds.
func TestBackground_ServerMassDeleteBecomesHolds(t *testing.T) {
	e := newEnv(t)
	e.srv.GuardLimit = 5
	for _, p := range []string{"a.md", "b.md", "c.md", "d.md"} {
		e.write(p, "content of "+p)
	}
	e.setup()
	e.remove("b.md")
	e.remove("c.md")
	e.srv.FailNext("commit", 409, "mass_delete")
	r := e.mustPass(bg)
	if r.NeedsConfirm != nil {
		t.Fatal("background never asks")
	}
	if got := holdPaths(e.state(), "to_server"); !reflect.DeepEqual(got, []string{"b.md", "c.md"}) {
		t.Fatalf("%v", got)
	}
	if r.Conditions.DeletesHeld == nil || r.Conditions.DeletesHeld.Total != 2 {
		t.Fatalf("%+v", r.Conditions)
	}
	if _, ok := e.srv.File("b.md"); !ok {
		t.Fatal("refused delete must not have run")
	}
}

// Kind-change pairs that wait (the guard still asks) are listed and reported.
func TestBackground_KindChangeWaitingListed(t *testing.T) {
	e := newEnv(t)
	e.srv.DocTypes = &api.DocumentTypes{Extensions: scan.DefaultDocExtensions, CSVMinBytes: 10}
	e.write("data.csv", "a,b\n")
	e.write("x.md", "x")
	e.setup()
	e.srv.Truncated = true
	e.write("data.csv", "a,b\n1,2\n3,4\n5,6\n7,8\n9,10\n")
	r := e.mustPass(bg)
	if _, ok := e.srv.File("data.csv"); !ok {
		t.Fatal("the kind change must wait")
	}
	found := false
	for _, s := range r.NotSynced {
		if s.Path == "data.csv" && s.Reason == "kind_change_waiting" {
			found = true
		}
	}
	if !found {
		t.Fatalf("%+v", r.NotSynced)
	}
	c := r.Conditions
	if c.DeletesHeld == nil || c.DeletesHeld.Total != 1 || !reflect.DeepEqual(c.DeletesHeld.Paths, []string{"data.csv"}) {
		t.Fatalf("%+v", c.DeletesHeld)
	}
	if len(e.state().BgHolds) != 0 {
		t.Fatal("a waiting kind change is not a hold")
	}
}

// Any foreground pass drops a to_server hold whose file was re-created and synced.
func TestForeground_RecreatedFileClearsStaleHold(t *testing.T) {
	e := newEnv(t)
	e.write("a.md", "a")
	e.write("d.pdf", pdf)
	e.setup()
	e.remove("d.pdf")
	e.mustPass(bg)
	e.write("d.pdf", "%PDF a new version \x00")
	r := e.mustPass()
	if r.Exec.Uploaded != 1 || len(e.state().BgHolds) != 0 {
		t.Fatalf("%+v %+v", r.Exec, e.state().BgHolds)
	}
}

func TestBackground_UnreadableRoot(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permission bits don't stop this user")
	}
	e := newEnv(t)
	e.setup()
	if err := os.Chmod(e.root, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(e.root, 0o755) })
	r, _ := e.pass(bg)
	if r.Conditions == nil || r.Conditions.FolderMissing == nil || r.Conditions.FolderMissing.Reason != "unreadable" {
		t.Fatalf("%+v", r.Conditions)
	}
}

// Only guard holds are reported as deletes_held; budget holds wait for the window and are
// never put to the user.
func TestBuildConditions_BudgetHoldsNotDeletesHeld(t *testing.T) {
	st := &state.State{BgHolds: []state.Hold{
		{Path: "budget.md", Dir: state.HoldToServer, Budget: true, Since: t0},
		{Path: "guard.md", Dir: state.HoldToServer, Since: t0},
	}}
	c := buildConditions(st, scan.Scan{}, classify.Plan{}, t0)
	if c.DeletesHeld == nil || !reflect.DeepEqual(c.DeletesHeld.Paths, []string{"guard.md"}) || c.DeletesHeld.Total != 1 {
		t.Fatalf("%+v", c.DeletesHeld)
	}
	st.BgHolds = st.BgHolds[:1]
	if c := buildConditions(st, scan.Scan{}, classify.Plan{}, t0); c.DeletesHeld != nil {
		t.Fatalf("budget only: %+v", c.DeletesHeld)
	}
}
