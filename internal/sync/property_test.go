package sync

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
	"testing"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/exec"
	"github.com/aiblewmymind/bridget-cli/internal/fakeserver"
	"github.com/aiblewmymind/bridget-cli/internal/hash"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
	"github.com/aiblewmymind/bridget-cli/internal/scan"
	"github.com/aiblewmymind/bridget-cli/internal/state"
	"github.com/aiblewmymind/bridget-cli/internal/trash"
	"pgregory.net/rapid"
)

var propPaths = []string{"a.md", "b.md", "dir/c.md", "dir/d.txt", "tasks/t.md", "p/x.md", "p/y.md", "q/z.md", "doc.pdf", "A.md", "bridget-documents.md"}

const propFolderID = "propfolderpropfolderpropfold01"

// propAttr marks chosen files as cloud placeholders (never read by the program).
type propAttr struct{ names map[string]bool }

func (a *propAttr) IsPlaceholder(p string, _ fs.FileInfo) bool { return a.names[filepath.Base(p)] }

// world is one randomised run: a folder, a fake server, and the oracle's records.
type world struct {
	rt         *rapid.T
	home       string
	root       string
	srv        *fakeserver.Server
	cfg        config.Config
	c          *api.Client
	attr       *propAttr
	cleanSyncs int
	pro        bool
	nonce      int
	locked     []string // chmod 000 paths, restored before cleanup
}

func newWorld(rt *rapid.T) *world {
	home, _ := os.MkdirTemp("", "bridget-prop-home-")
	root, _ := os.MkdirTemp("", "bridget-prop-root-")
	os.Setenv("BRIDGET_HOME", home)
	s := fakeserver.New()
	s.MaxFileBytes = 4096
	s.GuardLimit = 3
	os.WriteFile(filepath.Join(root, ".amplifiers-folder-id"), []byte(propFolderID), 0o644)
	cfg := config.Config{Server: s.URL(), ContextHost: "ctx", Folder: root, FolderID: propFolderID, Label: "Folder"}
	config.Save(cfg)
	return &world{rt: rt, home: home, root: root, srv: s, cfg: cfg, c: api.New(s.URL(), s.Token, "Claude Code", s.HTTPClient()), pro: true, attr: &propAttr{names: map[string]bool{}}}
}

func (w *world) unlockAll() {
	for _, p := range w.locked {
		os.Chmod(p, 0o755)
	}
	w.locked = nil
}

func (w *world) close() {
	w.unlockAll()
	w.srv.Close()
	os.RemoveAll(w.home)
	os.RemoveAll(w.root)
}

func (w *world) abs(rel string) string { return filepath.Join(w.root, filepath.FromSlash(rel)) }

// snapshot maps every readable folder file (outside our id file and .git) to its bytes.
func (w *world) snapshot() map[string][]byte {
	out := map[string][]byte{}
	filepath.WalkDir(w.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(w.root, p)
		rel = filepath.ToSlash(rel)
		if rel == ".amplifiers-folder-id" || strings.Contains("/"+rel, "/.git/") {
			return nil
		}
		if b, err := os.ReadFile(p); err == nil {
			out[rel] = b
		}
		return nil
	})
	return out
}

func (w *world) projectDirs() []string {
	var out []string
	filepath.WalkDir(w.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() || p == w.root {
			return nil
		}
		if _, e := os.Lstat(filepath.Join(p, ".git")); e == nil {
			rel, _ := filepath.Rel(w.root, p)
			out = append(out, filepath.ToSlash(rel))
			return filepath.SkipDir
		}
		return nil
	})
	return out
}

func inDirs(rel string, dirs []string) bool {
	for _, d := range dirs {
		if rel == d || strings.HasPrefix(rel, d+"/") {
			return true
		}
	}
	return false
}

// trashFor returns every safety copy kept for path p (case-insensitively: macOS).
func (w *world) trashFor(p string) [][]byte {
	items, _ := trash.List(propFolderID, "")
	var out [][]byte
	for _, it := range items {
		if strings.EqualFold(it.Path, p) {
			if b, err := os.ReadFile(it.TrashPath); err == nil {
				out = append(out, b)
			}
		}
	}
	return out
}

func containsBytes(set [][]byte, b []byte) bool {
	for _, x := range set {
		if bytes.Equal(x, b) {
			return true
		}
	}
	return false
}

// copiesOf returns the conflict copies of p present after a step.
func copiesOf(p string, after map[string][]byte) [][]byte {
	dir, base := path.Split(p)
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	var out [][]byte
	for q, b := range after {
		qd, qb := path.Split(q)
		if strings.EqualFold(qd, dir) && strings.HasPrefix(strings.ToLower(qb), strings.ToLower(stem)+".from-") && strings.HasSuffix(qb, ext) {
			out = append(out, b)
		}
	}
	return out
}

// checkNoLoss, per path: a version of p that a program step removed or replaced must be in p's
// server history, in a safety copy of p, or in a conflict copy of p. A version the server never
// held can only be saved by the trash or a copy (so disabling the trash fails this test).
func (w *world) checkNoLoss(step string, before map[string][]byte, midEdits map[string][]byte) {
	after := w.snapshot()
	all := map[string][][]byte{}
	for p, b := range before {
		all[p] = append(all[p], b)
	}
	for p, b := range midEdits {
		all[p] = append(all[p], b)
	}
	for p, versions := range all {
		for _, b := range versions {
			cur, ok := after[p]
			if !ok {
				for q, v := range after { // case-insensitive filesystem: same file, other spelling
					if strings.EqualFold(q, p) {
						cur, ok = v, true
					}
				}
			}
			if ok && bytes.Equal(cur, b) {
				continue
			}
			if containsBytes(w.srv.ContentsFor(p), b) || containsBytes(w.trashFor(p), b) || containsBytes(copiesOf(p, after), b) {
				continue
			}
			// a different spelling of the same path on the server (case-insensitive FS)
			found := false
			for _, q := range propPaths {
				if strings.EqualFold(q, p) && containsBytes(w.srv.ContentsFor(q), b) {
					found = true
				}
			}
			if !found {
				w.rt.Fatalf("%s lost a version of %s (%d bytes: %q)", step, p, len(b), trunc(b))
			}
		}
	}
}

func trunc(b []byte) string {
	if len(b) > 40 {
		return string(b[:40]) + "…"
	}
	return string(b)
}

func (w *world) subtrees(dirs []string) map[string][]byte {
	out := map[string][]byte{}
	for _, d := range dirs {
		filepath.WalkDir(w.abs(d), func(p string, de fs.DirEntry, err error) error {
			if err == nil && !de.IsDir() {
				rel, _ := filepath.Rel(w.root, p)
				b, _ := os.ReadFile(p)
				out[filepath.ToSlash(rel)] = b
			}
			return nil
		})
	}
	return out
}

func sameMap(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if !bytes.Equal(b[k], v) {
			return false
		}
	}
	return true
}

type syncMode struct {
	allowDeletes, acceptLocal bool
	crashAt                   int  // 0 = none
	between                   bool // a user edit after classify, before execute
	midWrite                  bool // a user edit between a temp write and its rename
	mayHaveSaved              bool
}

func (w *world) sync(m syncMode) {
	before := w.snapshot()
	projects := w.projectDirs()
	projBefore := w.subtrees(projects)
	mid := map[string][]byte{}
	ops := 0
	userEdit := func(p string) {
		// The user's own overwrite replaces the old version (not the program's doing).
		for k := range before {
			if strings.EqualFold(k, p) {
				delete(before, k)
			}
		}
		w.nonce++
		b := []byte(fmt.Sprintf("typed by the user %d\n", w.nonce))
		os.MkdirAll(filepath.Dir(w.abs(p)), 0o755)
		if os.WriteFile(w.abs(p), b, 0o644) == nil {
			mid[p] = b
		}
	}
	o := Options{Config: w.cfg, Label: "Claude Code", Client: w.c, LockWait: time.Second, AllowDeletes: m.allowDeletes, AcceptLocal: m.acceptLocal, MinInterval: time.Microsecond, Attr: w.attr}
	fault := false
	midDone := false
	o.Fail = func(op string) bool {
		ops++
		if m.midWrite && !midDone && op == "before_rename" {
			midDone = true
			// edit some existing file (often the one being written)
			for _, p := range propPaths {
				if _, err := os.Stat(w.abs(p)); err == nil && !inDirs(p, projects) && !w.attr.names[path.Base(p)] {
					userEdit(p)
					break
				}
			}
		}
		return m.crashAt > 0 && ops == m.crashAt
	}
	if m.between {
		o.Between = func() { userEdit("a.md") }
	}
	if m.mayHaveSaved {
		w.srv.MayHaveSavedNext()
		fault = true
	}
	rep, err := Pass(context.Background(), o)
	if err != nil && !errors.Is(err, exec.ErrCrash) && !errors.Is(err, exec.ErrClientBug) {
		w.rt.Fatalf("sync error: %v", err)
	}
	if errors.Is(err, exec.ErrClientBug) {
		w.rt.Fatalf("client bug: the program sent a request the server refuses")
	}
	if errors.Is(err, exec.ErrCrash) {
		fault = true
	}
	if os.Getenv("PROP_DEBUG") != "" {
		fmt.Printf("SYNC mode=%+v err=%v plan up=%v dl=%v ldel=%v copies=%v resolve=%v frozen=%v exec=%+v\n", m, err, rep.Plan.TextUploads, rep.Plan.Downloads, rep.Plan.LocalDeletes, rep.Plan.ConflictCopies, rep.Plan.Resolve, rep.Plan.Frozen, rep.Exec)
	}
	w.checkNoLoss("sync", before, mid)
	if !sameMap(projBefore, w.subtrees(projects)) {
		w.rt.Fatalf("a sync step changed a code project")
	}
	clean := !fault && w.pro && rep.NeedsConfirm == nil && !m.between && !m.midWrite && !rep.Unavailable && !rep.Exec.Partial && err == nil && len(w.locked) == 0
	if clean {
		w.cleanSyncs++
	} else {
		w.cleanSyncs = 0
	}
	if w.cleanSyncs >= 2 {
		w.checkConvergence(rep)
	}
}

// checkConvergence: after two consecutive clean syncs, every synced text entry equals the
// server head (modulo line endings), unless it is listed.
func (w *world) checkConvergence(rep Report) {
	st, _ := state.Load(paths.FolderState(propFolderID))
	listed := map[string]bool{}
	for _, s := range rep.NotSynced {
		listed[s.Path] = true
	}
	for _, c := range rep.Exec.Conflicts {
		listed[c.Path] = true
	}
	for _, h := range st.Held {
		listed[h] = true
	}
	projects := w.projectDirs()
	srvFiles := w.srv.Files()
	for p, e := range st.Files {
		if e.Source != state.SourceGit || e.Base == "" || e.Conflict != nil || e.Unsynced != nil || inDirs(p, projects) || w.attr.names[path.Base(p)] {
			continue
		}
		local, err := os.ReadFile(w.abs(p))
		if err != nil {
			continue
		}
		srvText, ok := srvFiles[p]
		if !ok {
			continue
		}
		if !bytes.Equal(hash.ToEOL(local, "lf"), hash.ToEOL([]byte(srvText), "lf")) && !listed[p] {
			w.rt.Fatalf("not converged: %s local %q server %q", p, trunc(local), trunc([]byte(srvText)))
		}
	}
}

func (w *world) pick(label string) string {
	return rapid.SampledFrom(propPaths).Draw(w.rt, label)
}

// content is unique per call (a nonce line at a random position), so a lost version can't be
// "found" in another file by coincidence.
func (w *world) content() []byte {
	w.nonce++
	n := fmt.Sprintf("n%d", w.nonce)
	switch rapid.IntRange(0, 9).Draw(w.rt, "kind") {
	case 0:
		return []byte{}
	case 1:
		return []byte("bin\x00ary " + n)
	case 2:
		return append(bytes.Repeat([]byte("x"), 5000), n...) // over the server's 4 KiB text limit
	case 3:
		return []byte("line one\r\n" + n + "\r\nline two\r\n")
	default:
		lines := rapid.SliceOfN(rapid.SampledFrom([]string{"alpha", "beta", "gamma", "delta", "status: open", "status: done", "task: t"}), 1, 6).Draw(w.rt, "lines")
		at := rapid.IntRange(0, len(lines)).Draw(w.rt, "at")
		lines = append(lines[:at], append([]string{n}, lines[at:]...)...)
		return []byte(strings.Join(lines, "\n") + "\n")
	}
}

func (w *world) copies() []string {
	var out []string
	for p := range w.snapshot() {
		if scan.IsConflictCopyName(p) {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

func TestProperty_NoLocalBytesEverLost(t *testing.T) {
	oldHome, hadHome := os.LookupEnv("BRIDGET_HOME")
	defer func() {
		if hadHome {
			os.Setenv("BRIDGET_HOME", oldHome)
		} else {
			os.Unsetenv("BRIDGET_HOME")
		}
	}()
	rapid.Check(t, func(rt *rapid.T) {
		w := newWorld(rt)
		defer w.close()
		steps := rapid.IntRange(1, 60).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			switch rapid.IntRange(0, 21).Draw(rt, "action") {
			case 0, 1: // local edit / create
				p := w.pick("path")
				if inDirs(p, w.projectDirs()) {
					continue
				}
				os.MkdirAll(filepath.Dir(w.abs(p)), 0o755)
				os.WriteFile(w.abs(p), w.content(), 0o644)
				w.cleanSyncs = 0
			case 2: // local delete
				os.Remove(w.abs(w.pick("path")))
				w.cleanSyncs = 0
			case 3: // rename (incl. case-only)
				from, to := w.pick("from"), w.pick("to")
				if from != to {
					if _, err := os.Stat(w.abs(to)); err != nil {
						os.MkdirAll(filepath.Dir(w.abs(to)), 0o755)
						os.Rename(w.abs(from), w.abs(to))
					}
				}
				w.cleanSyncs = 0
			case 4, 5: // another AI edits or creates on the server
				p := w.pick("srvpath")
				if p == "doc.pdf" {
					w.srv.SetDoc(p, append([]byte("%PDF server \x00"), w.content()...), "application/pdf")
				} else {
					w.srv.SetFile(p, string(w.content()), "ChatGPT")
				}
				w.cleanSyncs = 0
			case 6: // another AI deletes
				p := w.pick("srvdel")
				w.srv.DeleteFile(p, "ChatGPT")
				w.srv.DeleteDoc(p)
				w.cleanSyncs = 0
			case 7: // task status change on the server
				if txt, ok := w.srv.File("tasks/t.md"); ok {
					w.srv.SetFile("tasks/t.md", strings.Replace(txt, "status: open", "status: doing", 1), "Grok")
				} else {
					w.srv.SetFile("tasks/t.md", "task: t\nstatus: open\n\nbody\n", "Grok")
				}
				w.cleanSyncs = 0
			case 8, 9, 10:
				w.sync(syncMode{})
			case 11:
				w.sync(syncMode{allowDeletes: true})
			case 12:
				w.sync(syncMode{acceptLocal: true})
			case 13: // faults: a crash, an edit mid-pass, an edit mid-write, may_have_saved
				switch rapid.IntRange(0, 3).Draw(rt, "fault") {
				case 0:
					w.sync(syncMode{crashAt: rapid.IntRange(1, 12).Draw(rt, "crashAt")})
				case 1:
					w.sync(syncMode{between: true})
				case 2:
					w.sync(syncMode{midWrite: true})
				default:
					w.sync(syncMode{mayHaveSaved: true})
				}
			case 14: // state lost (forces recovery) / Pro lapses or returns
				if rapid.Bool().Draw(rt, "stateLoss") {
					os.Remove(paths.FolderState(propFolderID))
				} else {
					w.pro = !w.pro
					w.srv.Pro = w.pro
				}
				w.cleanSyncs = 0
			case 15: // restore --local of a random safety copy
				items, _ := trash.List(propFolderID, "")
				if len(items) == 0 {
					continue
				}
				it := items[rapid.IntRange(0, len(items)-1).Draw(rt, "item")]
				if inDirs(it.Path, w.projectDirs()) || w.attr.names[path.Base(it.Path)] {
					continue
				}
				before := w.snapshot()
				b, _ := os.ReadFile(it.TrashPath)
				_ = exec.SafeReplace(w.root, trash.Open(propFolderID, time.Now()), it.Path, b, "")
				w.checkNoLoss("restore --local", before, nil)
				w.cleanSyncs = 0
			case 16: // unlink then link again
				before := w.snapshot()
				os.Remove(paths.FolderState(propFolderID))
				if !sameMap(before, w.snapshot()) {
					rt.Fatalf("unlink changed the folder")
				}
				w.srv.ReleaseClaim(propFolderID)
				w.cleanSyncs = 0
			case 17: // code projects: create, remove .git, or edit inside
				dir := rapid.SampledFrom([]string{"p", "q"}).Draw(rt, "projdir")
				switch rapid.IntRange(0, 2).Draw(rt, "projop") {
				case 0:
					os.MkdirAll(filepath.Join(w.abs(dir), ".git"), 0o755)
					os.WriteFile(filepath.Join(w.abs(dir), ".git", "HEAD"), []byte("ref\n"), 0o644)
				case 1:
					os.RemoveAll(filepath.Join(w.abs(dir), ".git"))
				default:
					os.MkdirAll(w.abs(dir), 0o755)
					os.WriteFile(filepath.Join(w.abs(dir), "x.md"), w.content(), 0o644)
				}
				w.cleanSyncs = 0
			case 18: // the user edits or deletes a conflict copy
				cps := w.copies()
				if len(cps) == 0 {
					continue
				}
				cp := cps[rapid.IntRange(0, len(cps)-1).Draw(rt, "copy")]
				if rapid.Bool().Draw(rt, "copyDelete") {
					os.Remove(w.abs(cp))
				} else {
					os.WriteFile(w.abs(cp), w.content(), 0o644)
				}
				w.cleanSyncs = 0
			case 19: // a file becomes (or stops being) a cloud placeholder
				p := w.pick("placeholder")
				b := path.Base(p)
				w.attr.names[b] = !w.attr.names[b]
				w.cleanSyncs = 0
			case 20: // an unreadable file or folder appears, or everything becomes readable again
				if len(w.locked) > 0 || os.Getuid() == 0 {
					w.unlockAll()
				} else {
					p := rapid.SampledFrom([]string{"a.md", "b.md", "dir", "tasks/t.md"}).Draw(rt, "lock")
					if _, err := os.Stat(w.abs(p)); err == nil {
						os.Chmod(w.abs(p), 0)
						w.locked = append(w.locked, w.abs(p))
					}
				}
				w.cleanSyncs = 0
			case 21: // ignore rules change
				pat := rapid.SampledFrom([]string{"", "*.txt\n", "dir/\n", "*.md\n!a.md\n"}).Draw(rt, "ignore")
				if pat == "" {
					os.Remove(w.abs(".gitignore"))
				} else {
					os.WriteFile(w.abs(".gitignore"), []byte(pat), 0o644)
				}
				w.cleanSyncs = 0
			}
		}
	})
}
