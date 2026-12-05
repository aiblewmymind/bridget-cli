package sync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	gosync "sync"
	"testing"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/classify"
	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/exec"
	"github.com/aiblewmymind/bridget-cli/internal/fakeserver"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
	"github.com/aiblewmymind/bridget-cli/internal/state"
)

type env struct {
	t    *testing.T
	root string
	srv  *fakeserver.Server
	cfg  config.Config
	c    *api.Client
}

func newEnv(t *testing.T) *env {
	t.Setenv("BRIDGET_HOME", t.TempDir())
	s := fakeserver.New()
	t.Cleanup(s.Close)
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, ".amplifiers-folder-id"), []byte("folderidfolderidfolderid0001"), 0o644)
	cfg := config.Config{Server: s.URL(), ContextHost: "ctx", Folder: root, FolderID: "folderidfolderidfolderid0001", Label: "Folder"}
	config.Save(cfg)
	return &env{t: t, root: root, srv: s, cfg: cfg, c: api.New(s.URL(), s.Token, "Claude Code", s.HTTPClient())}
}

func (e *env) write(rel, content string) {
	p := filepath.Join(e.root, filepath.FromSlash(rel))
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, []byte(content), 0o644)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(p, old, old)
}

func (e *env) opts() Options {
	return Options{Config: e.cfg, Label: "Claude Code", Client: e.c, LockWait: time.Second, MinInterval: time.Millisecond}
}

func (e *env) pass(mod ...func(*Options)) (Report, error) {
	o := e.opts()
	for _, m := range mod {
		m(&o)
	}
	return Pass(context.Background(), o)
}

func (e *env) mustPass(mod ...func(*Options)) Report {
	e.t.Helper()
	r, err := e.pass(mod...)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *env) state() state.State {
	st, _ := state.Load(paths.FolderState(e.cfg.FolderID))
	return st
}

func TestPass_FirstLinkThenNormal(t *testing.T) {
	e := newEnv(t)
	e.srv.SetFile("brief.md", "hello\n", "ChatGPT")
	e.write("mine.md", "local")
	r := e.mustPass()
	if ExitCode(r, nil) != 3 || r.NeedsConfirm.Reason != "recovery" || r.Exec.Downloaded != 1 {
		t.Fatalf("exit %d %+v", ExitCode(r, nil), r)
	}
	r = e.mustPass(func(o *Options) { o.AcceptLocal = true })
	if ExitCode(r, nil) != 0 || r.Exec.Uploaded != 1 {
		t.Fatalf("exit %d %+v", ExitCode(r, nil), r.Exec)
	}
	if e.state().Recovery {
		t.Fatal("recovery must end once nothing is held")
	}
}

func TestPass_ResumeAfterMayHaveSaved(t *testing.T) {
	e := newEnv(t)
	e.mustPass()
	e.write("a.md", "x")
	e.srv.MayHaveSavedNext()
	r := e.mustPass()
	if ExitCode(r, nil) != 5 {
		t.Fatalf("exit %d", ExitCode(r, nil))
	}
	r = e.mustPass()
	if ExitCode(r, nil) != 0 || r.Exec.Uploaded != 0 || len(r.Exec.Conflicts) != 0 {
		t.Fatalf("second pass must adopt: %+v", r.Exec)
	}
	if _, ok := e.state().Files["a.md"]; !ok {
		t.Fatal("adopted")
	}
}

func TestPass_ClaimHeldExits5(t *testing.T) {
	e := newEnv(t)
	e.srv.HoldClaim(e.cfg.FolderID, "Alex's MacBook", true)
	r := e.mustPass()
	if ExitCode(r, nil) != 5 || r.ClaimHeld == nil {
		t.Fatalf("%+v", r)
	}
	if m := Message(r, nil); m != "Your other computer (Alex's MacBook) already syncs this folder, and your cloud drive keeps it up to date here. If that computer is gone, run `bridget link --takeover`." {
		t.Fatal(m)
	}
}

func TestPass_UpdateRequiredExits7(t *testing.T) {
	e := newEnv(t)
	e.srv.MinClientVersion = "99.0.0"
	r := e.mustPass()
	if ExitCode(r, nil) != 7 {
		t.Fatalf("%d %+v", ExitCode(r, nil), r)
	}
}

func TestPass_MassDeleteExits3ThenAllowDeletes(t *testing.T) {
	e := newEnv(t)
	e.mustPass()
	for i := 0; i < 25; i++ {
		e.write(fmt.Sprintf("f%02d.md", i), "x")
	}
	e.mustPass()
	for i := 0; i < 25; i++ {
		os.Remove(filepath.Join(e.root, fmt.Sprintf("f%02d.md", i)))
	}
	r := e.mustPass()
	if ExitCode(r, nil) != 3 || r.NeedsConfirm.Reason != "mass_delete" || len(e.srv.Files()) != 25 {
		t.Fatalf("%d %+v", ExitCode(r, nil), r.NeedsConfirm)
	}
	r = e.mustPass(func(o *Options) { o.AllowDeletes = true })
	if ExitCode(r, nil) != 0 || len(e.srv.Files()) != 0 {
		t.Fatalf("%d %d", ExitCode(r, nil), len(e.srv.Files()))
	}
}

func TestPass_RecoveryHeldThenAcceptLocal(t *testing.T) {
	e := newEnv(t)
	e.write("mine.md", "m")
	r := e.mustPass()
	if r.NeedsConfirm == nil || r.NeedsConfirm.Held != 1 {
		t.Fatalf("%+v", r)
	}
	r = e.mustPass()
	if r.NeedsConfirm == nil || r.NeedsConfirm.Reason != "recovery" {
		t.Fatalf("still held: %+v", r.NeedsConfirm)
	}
	r = e.mustPass(func(o *Options) { o.AcceptLocal = true })
	if _, ok := e.srv.File("mine.md"); !ok || ExitCode(r, nil) != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestPass_ExpiredSyncRestartsOnce(t *testing.T) {
	e := newEnv(t)
	e.mustPass()
	e.write("a.md", "x")
	e.srv.FailNext("commit", 404, "not_found")
	r := e.mustPass()
	if ExitCode(r, nil) != 0 || r.Exec.Uploaded != 1 {
		t.Fatalf("%d %+v", ExitCode(r, nil), r.Exec)
	}
}

func TestPass_TwoConcurrentPasses(t *testing.T) {
	e := newEnv(t)
	e.mustPass()
	e.write("a.md", "x")
	var wg gosync.WaitGroup
	codes := make([]int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r, err := e.pass(func(o *Options) { o.LockWait = 10 * time.Second })
			codes[i] = ExitCode(r, err)
		}(i)
	}
	wg.Wait()
	if codes[0] != 0 || codes[1] != 0 || e.srv.Calls["commit"] != 1 {
		t.Fatalf("codes %v commits %d", codes, e.srv.Calls["commit"])
	}
}

func TestExitCodePrecedence(t *testing.T) {
	both := Report{UpdateRequired: "1", SignedOut: true}
	if ExitCode(both, config.ErrNotLinked) != 8 || ExitCode(both, nil) != 7 {
		t.Fatal("8 > 7")
	}
	r := Report{SignedOut: true, NeedsConfirm: &classify.Confirm{Reason: "mass_delete"}}
	if ExitCode(r, nil) != 4 || ExitCode(Report{NeedsConfirm: r.NeedsConfirm, Unavailable: true}, nil) != 3 {
		t.Fatal("4 > 3 > 5")
	}
	if ExitCode(Report{SignedOut: true, Unavailable: true}, nil) != 4 {
		t.Fatal("4 > 5")
	}
	conf := Report{Unavailable: true}
	conf.Exec.Conflicts = append(conf.Exec.Conflicts, exec.ConflictInfo{Path: "a"})
	conf.Exec.ReadOnly = true
	if ExitCode(conf, nil) != 2 {
		t.Fatal("2 > 6 > 5")
	}
	ro := Report{Unavailable: true}
	ro.Exec.ReadOnly = true
	if ExitCode(ro, nil) != 6 || ExitCode(Report{}, fmt.Errorf("x")) != 1 || ExitCode(Report{}, nil) != 0 {
		t.Fatal("6 > 5, 1, 0")
	}
}

func hashTree(t *testing.T, dirs ...string) string {
	h := sha256.New()
	for _, d := range dirs {
		filepath.WalkDir(d, func(p string, de fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			fi, _ := de.Info()
			fmt.Fprintf(h, "%s %v\n", p, de.IsDir())
			if !de.IsDir() {
				b, _ := os.ReadFile(p)
				h.Write(b)
				fmt.Fprintf(h, "%d", fi.ModTime().UnixNano())
			}
			return nil
		})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func TestStatusNeverWrites(t *testing.T) {
	e := newEnv(t)
	e.write("a.md", "x")
	e.mustPass(func(o *Options) { o.AcceptLocal = true })
	e.write("b.md", "pending")
	e.srv.SetFile("c.md", "incoming", "ChatGPT")
	before := hashTree(t, e.root, os.Getenv("BRIDGET_HOME"))
	r, err := Status(context.Background(), e.opts())
	if err != nil || len(r.Plan.TextUploads) != 1 || len(r.Plan.Downloads) != 1 {
		t.Fatalf("%v %+v", err, r.Plan)
	}
	if hashTree(t, e.root, os.Getenv("BRIDGET_HOME")) != before {
		t.Fatal("status changed files")
	}
}

func TestPass_ProjectsSentOnlyWhenChanged(t *testing.T) {
	e := newEnv(t)
	e.write("app/.git/HEAD", "ref\n")
	e.mustPass()
	if e.srv.Calls["projects"] != 1 || len(e.srv.ProjectsFor(e.cfg.FolderID)) != 1 {
		t.Fatalf("projects calls %d", e.srv.Calls["projects"])
	}
	e.mustPass()
	if e.srv.Calls["projects"] != 1 {
		t.Fatal("unchanged list must not be re-sent")
	}
}

func TestPass_ProjectsNotSentWhenReadOnly(t *testing.T) {
	e := newEnv(t)
	e.mustPass()
	e.write("app/.git/HEAD", "ref\n")
	e.write("x.md", "upload me")
	e.srv.Pro = false
	r := e.mustPass()
	if !r.Exec.ReadOnly || e.srv.Calls["projects"] != 1 {
		// first pass sent the (empty) list; the read-only pass must not send again
		t.Fatalf("readonly %v calls %d", r.Exec.ReadOnly, e.srv.Calls["projects"])
	}
}

func TestPass_ProjectsErrorDoesNotFailSync(t *testing.T) {
	e := newEnv(t)
	e.write("app/.git/HEAD", "ref\n")
	e.srv.FailNext("projects", 400, "bad_request")
	r := e.mustPass()
	if r.ProjectsError == "" || ExitCode(r, nil) != 0 {
		t.Fatalf("%d %+v", ExitCode(r, nil), r)
	}
}

func TestPass_ClaimMovedResendsProjects(t *testing.T) {
	e := newEnv(t)
	e.write("app/.git/HEAD", "ref\n")
	e.mustPass()
	if e.state().ProjectsSent == "" {
		t.Fatal("precondition: list sent")
	}
	calls := e.srv.Calls["projects"]
	e.mustPass()
	if e.srv.Calls["projects"] != calls {
		t.Fatal("unchanged list, same holder: no call")
	}
	// The claim moves (another computer held it; now this one claims afresh).
	e.srv.ReleaseClaim(e.cfg.FolderID)
	e.mustPass()
	if e.srv.Calls["projects"] != calls+1 {
		t.Fatalf("list must be re-sent after the claim moved: %d → %d", calls, e.srv.Calls["projects"])
	}
}
