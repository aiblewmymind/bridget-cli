package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/scan"
	"github.com/aiblewmymind/bridget-cli/internal/state"
)

func write(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// stateOf records the folder's current files in a state, as a pass would.
func stateOf(t *testing.T, root string, excludes []string, skip ...string) state.State {
	t.Helper()
	local, err := scan.Stats(context.Background(), root, excludes)
	if err != nil {
		t.Fatal(err)
	}
	st := state.New("fid")
	st.Excludes = excludes
	for p, s := range local {
		skipped := false
		for _, x := range skip {
			skipped = skipped || x == p
		}
		if !skipped {
			st.Files[p] = state.Entry{Size: s.Size, MtimeNs: s.MtimeNs}
		}
	}
	return st
}

func bump(t *testing.T, root, rel string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	m := fi.ModTime().Add(3 * time.Second)
	if err := os.Chtimes(p, m, m); err != nil {
		t.Fatal(err)
	}
}

func settled(t *testing.T, root string, st state.State) *Detector {
	t.Helper()
	d := NewDetector(scan.Stats)
	if !d.Changed(context.Background(), root, st) {
		t.Fatal("before any pass, everything is a change")
	}
	d.Settle(st, st)
	return d
}

func TestDetector(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	write(t, root, "notes.md", "a")
	write(t, root, ".claude/skills/x/SKILL.md", "s")
	write(t, root, ".github/workflow.yml", "w")
	write(t, root, ".gitignore", "secret.txt\n")
	write(t, root, "secret.txt", "s")
	write(t, root, "node_modules/x.js", "x")
	write(t, root, "build/out.js", "x")
	write(t, root, "proj/.git/HEAD", "x")
	write(t, root, "proj/main.go", "x")
	write(t, root, ".amplifiers-folder-id", "fid")
	excl := []string{"build/"}
	st := stateOf(t, root, excl)
	if _, ok := st.Files[".claude/skills/x/SKILL.md"]; !ok {
		t.Fatal(".claude files sync, so the change check must see them")
	}
	for _, p := range []string{"secret.txt", "node_modules/x.js", "build/out.js", "proj/main.go", ".amplifiers-folder-id"} {
		if _, ok := st.Files[p]; ok {
			t.Fatalf("%s must be skipped like the pass skips it", p)
		}
	}
	d := settled(t, root, st)

	t.Run("no change", func(t *testing.T) {
		if d.Changed(ctx, root, st) {
			t.Fatal("nothing changed")
		}
	})
	t.Run("ignored edits are not changes", func(t *testing.T) {
		write(t, root, "secret.txt", "longer secret")
		write(t, root, "node_modules/y.js", "y")
		write(t, root, "build/new.js", "n")
		write(t, root, "proj/other.go", "o")
		if d.Changed(ctx, root, st) {
			t.Fatal("ignored files changed only")
		}
	})
	t.Run(".claude and .github edits are changes", func(t *testing.T) {
		for _, rel := range []string{".claude/skills/x/SKILL.md", ".github/workflow.yml"} {
			bump(t, root, rel)
			if !d.Changed(ctx, root, st) {
				t.Fatalf("%s edit not seen", rel)
			}
			before := st
			st = stateOf(t, root, excl)
			d.Settle(before, st)
		}
	})
	t.Run("edit, add and delete", func(t *testing.T) {
		write(t, root, "notes.md", "ab")
		if !d.Changed(ctx, root, st) {
			t.Fatal("edit not seen")
		}
		before := st
		st = stateOf(t, root, excl)
		d.Settle(before, st)
		write(t, root, "new.md", "n")
		if !d.Changed(ctx, root, st) {
			t.Fatal("add not seen")
		}
		before = st
		st = stateOf(t, root, excl)
		d.Settle(before, st)
		os.Remove(filepath.Join(root, "new.md"))
		if !d.Changed(ctx, root, st) {
			t.Fatal("delete not seen")
		}
	})
}

// A file the pass never records (a video) or a held delete must not trigger a pass every
// minute; a new edit still does.
func TestDetectorLeftoversDontRetrigger(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	write(t, root, "a.md", "a")
	write(t, root, "held.md", "h")
	write(t, root, "clip.mp4", "v")
	st := stateOf(t, root, nil, "clip.mp4")
	os.Remove(filepath.Join(root, "held.md")) // held: the state keeps it
	d := NewDetector(scan.Stats)
	d.Changed(ctx, root, st)
	d.Settle(st, st)
	for i := 0; i < 3; i++ {
		if d.Changed(ctx, root, st) {
			t.Fatal("left-over disagreement re-triggered")
		}
	}
	bump(t, root, "clip.mp4")
	if !d.Changed(ctx, root, st) {
		t.Fatal("a changed left-over is a change")
	}
}

// An edit made while the pass ran (after its scan) is still a change on the next tick.
func TestDetectorEditDuringPass(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	write(t, root, "a.md", "a")
	st := stateOf(t, root, nil)
	d := NewDetector(scan.Stats)
	d.Changed(ctx, root, st) // the tick's snapshot, before the pass
	write(t, root, "a.md", "edited while the pass ran")
	d.Settle(st, st) // the pass saved the state it scanned
	if !d.Changed(ctx, root, st) {
		t.Fatal("edit during the pass was lost")
	}
}

func TestDetectorMissingRootOnce(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "gone")
	st := state.New("fid")
	st.Files["a.md"] = state.Entry{Size: 1}
	d := NewDetector(scan.Stats)
	d.Changed(ctx, root, st)
	d.Settle(st, st)
	if d.Changed(ctx, root, st) {
		t.Fatal("a root still missing is not a new change")
	}
	write(t, root, "a.md", "back")
	if !d.Changed(ctx, root, st) {
		t.Fatal("the root coming back is a change")
	}
}

// A file the pass itself downloaded, then deleted by the user, is a change: the pass created
// that disagreement (the tick's snapshot predates the download), so it isn't a leftover.
func TestDetectorDownloadThenUserDeleteIsChange(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	write(t, root, "a.md", "a")
	before := stateOf(t, root, nil)
	d := NewDetector(scan.Stats)
	d.Changed(ctx, root, before)         // tick snapshot: no x.md yet
	write(t, root, "x.md", "downloaded") // the pass downloads x.md
	after := stateOf(t, root, nil)
	d.Settle(before, after)
	if d.Changed(ctx, root, after) {
		t.Fatal("the downloaded file, unchanged, is not a change")
	}
	os.Remove(filepath.Join(root, "x.md"))
	if !d.Changed(ctx, root, after) {
		t.Fatal("the user deleting a downloaded file was hidden")
	}
}

// A file the pass moved to the local trash, restored by the user, is a change.
func TestDetectorRestoredTrashFileIsChange(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	write(t, root, "a.md", "a")
	write(t, root, "y.md", "y")
	before := stateOf(t, root, nil)
	d := NewDetector(scan.Stats)
	d.Changed(ctx, root, before) // tick snapshot: y.md present
	y := filepath.Join(root, "y.md")
	trash := filepath.Join(t.TempDir(), "y.md")
	if err := os.Rename(y, trash); err != nil { // removed in Bridget: the pass trashes it
		t.Fatal(err)
	}
	after := stateOf(t, root, nil)
	d.Settle(before, after)
	if d.Changed(ctx, root, after) {
		t.Fatal("nothing changed after the pass")
	}
	if err := os.Rename(trash, y); err != nil { // restored from the trash: same size and mtime
		t.Fatal(err)
	}
	if !d.Changed(ctx, root, after) {
		t.Fatal("a restored trash file was hidden")
	}
}

// Skipped and held paths survive the pass unchanged, so they stay quiet across passes.
func TestDetectorLeftoversSurviveSettles(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	write(t, root, "a.md", "a")
	write(t, root, "held.md", "h")
	write(t, root, "clip.mp4", "v")
	st := stateOf(t, root, nil, "clip.mp4")
	os.Remove(filepath.Join(root, "held.md"))
	d := NewDetector(scan.Stats)
	for i := 0; i < 3; i++ { // three passes that change nothing
		d.Changed(ctx, root, st)
		d.Settle(st, st)
	}
	if d.Changed(ctx, root, st) {
		t.Fatal("skipped or held paths re-triggered")
	}
}
