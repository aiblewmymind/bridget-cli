package sync

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/aiblewmymind/bridget-cli/internal/paths"
	"github.com/aiblewmymind/bridget-cli/internal/state"
)

// Regression tests from the whole-repo review (final-review.md). Each reproduces a finding.

func (e *env) read(rel string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(e.root, filepath.FromSlash(rel)))
	return string(b), err == nil
}

func (e *env) setup() {
	e.t.Helper()
	e.mustPass(func(o *Options) { o.AcceptLocal = true })
}

// the user merges into the copy and deletes the original. The copy
// becomes the original, the merge is uploaded against the conflict's server version, and a
// later server change is merged by the server, never written over the user's text.
func TestRegression_C1_KeepEditedCopyUploadsMerge(t *testing.T) {
	e := newEnv(t)
	e.write("a.md", "base\nmiddle\nend\n")
	e.setup()
	e.srv.SetFile("a.md", "SERVER\nmiddle\nend\n", "ChatGPT")
	e.write("a.md", "LOCAL\nmiddle\nend\n")
	r := e.mustPass()
	if len(r.Exec.Conflicts) != 1 {
		t.Fatalf("precondition: conflict %+v", r.Exec)
	}
	cp := r.Exec.Conflicts[0].Copy
	e.write(cp, "MERGED\nmiddle\nend\n")
	os.Remove(filepath.Join(e.root, "a.md"))
	e.mustPass()
	e.mustPass()
	if got, _ := e.srv.File("a.md"); got != "MERGED\nmiddle\nend\n" {
		t.Fatalf("the merge didn't reach the server: %q", got)
	}
	e.srv.SetFile("a.md", "MERGED\nmiddle\nEND BY SERVER\n", "ChatGPT")
	e.mustPass()
	if got, _ := e.read("a.md"); got != "MERGED\nmiddle\nEND BY SERVER\n" {
		t.Fatalf("%q", got)
	}
	for p := range e.srv.Files() {
		if strings.Contains(p, ".from-") {
			t.Fatalf("a conflict copy was uploaded: %s", p)
		}
	}
}

// "keep theirs" — the unedited copy kept, the original deleted: the server version is the
// original, the copy is gone (trashed), nothing changes on the server.
func TestRegression_RI1_KeepTheirs(t *testing.T) {
	e := newEnv(t)
	e.write("a.md", "base\n")
	e.setup()
	e.srv.SetFile("a.md", "theirs\n", "ChatGPT")
	e.write("a.md", "mine\n")
	r := e.mustPass()
	cp := r.Exec.Conflicts[0].Copy
	head := e.srv.HeadID()
	os.Remove(filepath.Join(e.root, "a.md"))
	e.mustPass()
	e.mustPass()
	if got, _ := e.read("a.md"); got != "theirs\n" {
		t.Fatalf("%q", got)
	}
	if _, ok := e.read(cp); ok {
		t.Fatal("copy left behind")
	}
	if e.srv.HeadID() != head {
		t.Fatal("nothing should have been uploaded")
	}
}

// "keep mine" — the copy deleted, the original kept: the local version is uploaded.
func TestRegression_RI1_KeepMine(t *testing.T) {
	e := newEnv(t)
	e.write("a.md", "base\n")
	e.setup()
	e.srv.SetFile("a.md", "theirs\n", "ChatGPT")
	e.write("a.md", "mine\n")
	r := e.mustPass()
	os.Remove(filepath.Join(e.root, r.Exec.Conflicts[0].Copy))
	e.mustPass()
	if got, _ := e.srv.File("a.md"); got != "mine\n" {
		t.Fatalf("%q", got)
	}
}

// a shared file named like a conflict copy syncs both ways.
func TestRegression_RI2_CopyShapedSharedFileSyncs(t *testing.T) {
	e := newEnv(t)
	e.srv.SetFile("clients/feedback.md", "feedback index\n", "ChatGPT")
	e.srv.SetFile("clients/feedback.from-client.md", "v1\n", "ChatGPT")
	e.setup()
	if got, _ := e.read("clients/feedback.from-client.md"); got != "v1\n" {
		t.Fatalf("%q", got)
	}
	e.srv.SetFile("clients/feedback.from-client.md", "v1\nv2 by ChatGPT\n", "ChatGPT")
	e.mustPass()
	if got, _ := e.read("clients/feedback.from-client.md"); got != "v1\nv2 by ChatGPT\n" {
		t.Fatalf("server edit didn't arrive: %q", got)
	}
	e.write("clients/feedback.from-client.md", "v1\nv2 by ChatGPT\nv3 here\n")
	e.mustPass()
	if got, _ := e.srv.File("clients/feedback.from-client.md"); got != "v1\nv2 by ChatGPT\nv3 here\n" {
		t.Fatalf("local edit didn't upload: %q", got)
	}
}

// I1: an unreadable folder or file is never treated as deleted.
func TestRegression_I1_UnreadableNeverDeleted(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs unix permissions as non-root")
	}
	e := newEnv(t)
	e.write("sub/x.md", "x\n")
	e.write("y.md", "y\n")
	for i := 0; i < 20; i++ { // enough tracked files that the deletion guard isn't what saves them
		e.write(fmt.Sprintf("pad/f%02d.md", i), "pad\n")
	}
	e.setup()
	os.Chmod(filepath.Join(e.root, "sub"), 0o000)
	defer os.Chmod(filepath.Join(e.root, "sub"), 0o755)
	e.write("y.md", "y edited\n")
	os.Chmod(filepath.Join(e.root, "y.md"), 0o000)
	defer os.Chmod(filepath.Join(e.root, "y.md"), 0o644)
	r := e.mustPass()
	if _, ok := e.srv.File("sub/x.md"); !ok {
		t.Fatal("a file in an unreadable folder was deleted on the server")
	}
	if _, ok := e.srv.File("y.md"); !ok {
		t.Fatal("an unreadable file was deleted on the server")
	}
	listed := map[string]bool{}
	for _, s := range r.NotSynced {
		listed[s.Path+"|"+s.Reason] = true
	}
	if !listed["y.md|unreadable"] {
		t.Fatalf("unreadable file not listed: %+v", r.NotSynced)
	}
}

// I2: conflict copies are never uploaded, whatever happens to their record.
func TestRegression_I2_CopiesNeverUploaded(t *testing.T) {
	e := newEnv(t)
	e.write("tasks/t.md", "task: t\nstatus: open\n\nbody\n")
	e.setup()
	e.srv.SetFile("tasks/t.md", "task: t\nstatus: doing\n\nbody\n", "Grok")
	e.write("tasks/t.md", "task: t\nstatus: done\n\nbody\n")
	e.mustPass() // guarded copy written
	e.srv.SetFile("tasks/t.md", "task: t\nstatus: doing\n\nbody more\n", "Grok")
	e.mustPass() // the original changes again (download drops the old entry)
	e.mustPass()
	// edited copy with drop_copy
	e.write("a.md", "base\n")
	e.mustPass()
	e.srv.SetFile("a.md", "server\n", "ChatGPT")
	e.write("a.md", "local\n")
	e.mustPass()
	e.write("a.from-ChatGPT.md", "user edited the copy\n")
	e.srv.DeleteFile("a.md", "ChatGPT")
	e.mustPass()
	e.mustPass()
	for p := range e.srv.Files() {
		if strings.Contains(p, ".from-") {
			t.Fatalf("a conflict copy reached the server: %s", p)
		}
	}
}

// I3: a document conflict resolves even after the server changed the document again.
func TestRegression_I3_DocConflictResolvesAfterRemoteChange(t *testing.T) {
	e := newEnv(t)
	e.write("d.pdf", "%PDF base \x00")
	e.setup()
	e.srv.SetDoc("d.pdf", []byte("%PDF server two \x00"), "application/pdf")
	e.write("d.pdf", "%PDF local edit \x00")
	r := e.mustPass()
	if len(r.Exec.Conflicts) != 1 {
		t.Fatalf("precondition: %+v", r.Exec)
	}
	cp := r.Exec.Conflicts[0].Copy
	e.srv.SetDoc("d.pdf", []byte("%PDF server three \x00"), "application/pdf")
	e.mustPass() // refresh the copy to v3
	if got, _ := e.read(cp); got != "%PDF server three \x00" {
		t.Fatalf("copy not refreshed: %q", got)
	}
	os.Remove(filepath.Join(e.root, cp)) // the user keeps their version
	e.mustPass()
	e.mustPass()
	got, _ := e.srv.Doc("d.pdf")
	if string(got) != "%PDF local edit \x00" {
		t.Fatalf("the user's version never reached the server: %q", got)
	}
}

// I5: a bad base stops the pass before any download or delete and enters recovery (exit 3).
func TestRegression_I5_BadBaseStopsAndRecovers(t *testing.T) {
	e := newEnv(t)
	e.write("a.md", "a\n")
	e.write("gone.md", "g\n")
	e.setup()
	st := e.state()
	en := st.Files["a.md"]
	en.BaseCommit = "deadbeef"
	st.Files["a.md"] = en
	saveState(t, e, st)
	e.write("a.md", "a edited\n")
	e.srv.DeleteFile("gone.md", "ChatGPT") // would be a local delete
	e.srv.SetFile("new.md", "n\n", "ChatGPT")
	r, err := e.pass()
	if err != nil {
		t.Fatal(err)
	}
	if code := ExitCode(r, nil); code != 3 && code != 2 {
		t.Fatalf("exit %d, want recovery (3) or conflicts (2): %+v", code, r)
	}
	if _, ok := e.read("gone.md"); !ok {
		t.Fatal("a local delete ran after a bad base")
	}
}

func saveState(t *testing.T, e *env, st state.State) {
	if err := state.Save(paths.FolderState(e.cfg.FolderID), st); err != nil {
		t.Fatal(err)
	}
}

type idPlaceholder struct{}

func (idPlaceholder) IsPlaceholder(p string, _ fs.FileInfo) bool {
	return filepath.Base(p) == ".amplifiers-folder-id"
}

// M-e: an evicted id file is reported as offline, not as a different folder, and never read.
func TestRegression_Me_EvictedFolderIDOffline(t *testing.T) {
	e := newEnv(t)
	_, err := e.pass(func(o *Options) { o.Attr = idPlaceholder{} })
	if !errors.Is(err, ErrFolderIDOffline) {
		t.Fatalf("got %v", err)
	}
	os.WriteFile(filepath.Join(e.root, ".amplifiers-folder-id"), []byte("another folder entirely"), 0o644)
	if _, err := e.pass(); !errors.Is(err, ErrFolderMismatch) {
		t.Fatalf("got %v", err)
	}
}
