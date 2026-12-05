package trash

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/paths"
)

func setup(t *testing.T) string {
	t.Setenv("BRIDGET_HOME", t.TempDir())
	return t.TempDir()
}

func put(t *testing.T, root, rel, content string, mt time.Time) {
	p := filepath.Join(root, filepath.FromSlash(rel))
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, []byte(content), 0o644)
	os.Chtimes(p, mt, mt)
}

func TestTrash_KeepPreservesBytesAndMtime(t *testing.T) {
	root := setup(t)
	mt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	put(t, root, "a/b.md", "old bytes", mt)
	b := Open("f", time.Now())
	tp, err := b.Keep(root, "a/b.md")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(tp)
	fi, _ := os.Stat(tp)
	if string(got) != "old bytes" || !fi.ModTime().Equal(mt) {
		t.Fatalf("%q %v", got, fi.ModTime())
	}
	if _, err := os.Stat(filepath.Join(root, "a/b.md")); err != nil {
		t.Fatal("Keep must leave the original")
	}
}

type failFS struct {
	osFS
	copyErr, renameErr error
	removed            []string
}

func (f *failFS) Copy(a, b string) error {
	if f.copyErr != nil {
		return f.copyErr
	}
	return f.osFS.Copy(a, b)
}
func (f *failFS) Rename(a, b string) error {
	if f.renameErr != nil {
		return f.renameErr
	}
	return f.osFS.Rename(a, b)
}
func (f *failFS) Remove(n string) error { f.removed = append(f.removed, n); return os.Remove(n) }

func TestTrash_TakeRemovesOnlyAfterDurableCopy(t *testing.T) {
	root := setup(t)
	put(t, root, "x.md", "keep me", time.Now())
	f := &failFS{renameErr: &os.LinkError{Op: "rename", Err: syscall.EXDEV}, copyErr: errors.New("disk error")}
	if _, err := OpenFS("f", time.Now(), f).Take(root, "x.md"); err == nil {
		t.Fatal("want error")
	}
	if b, _ := os.ReadFile(filepath.Join(root, "x.md")); string(b) != "keep me" {
		t.Fatal("original touched")
	}
}

func TestTrash_CrossVolumeCopiesThenDeletes(t *testing.T) {
	root := setup(t)
	put(t, root, "x.md", "bytes", time.Now())
	f := &failFS{renameErr: &os.LinkError{Op: "rename", Err: syscall.EXDEV}}
	tp, err := OpenFS("f", time.Now(), f).Take(root, "x.md")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(tp); string(b) != "bytes" {
		t.Fatal("copy missing")
	}
	if _, err := os.Stat(filepath.Join(root, "x.md")); !errors.Is(err, os.ErrNotExist) || len(f.removed) != 1 {
		t.Fatal("original must be removed after the copy")
	}
}

func TestTrash_FailureSkipsChange(t *testing.T) {
	root := setup(t)
	put(t, root, "x.md", "bytes", time.Now())
	f := &failFS{copyErr: syscall.ENOSPC}
	if _, err := OpenFS("f", time.Now(), f).Keep(root, "x.md"); err == nil || !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("want ENOSPC, got %v", err)
	}
}

func TestTrash_PruneNeverBefore30Days(t *testing.T) {
	setup(t)
	now := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for _, d := range []int{29, 31} {
		os.MkdirAll(filepath.Join(paths.Trash("f"), now.Add(-time.Duration(d)*24*time.Hour).Format(stampLayout), "a"), 0o700)
	}
	n, err := Prune("f", 7, now)
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	entries, _ := os.ReadDir(paths.Trash("f"))
	if len(entries) != 1 {
		t.Fatalf("%v", entries)
	}
}

func TestTrash_ListNewestFirst(t *testing.T) {
	root := setup(t)
	put(t, root, "a.md", "v1", time.Now())
	OpenFS("f", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), osFS{}).Keep(root, "a.md")
	put(t, root, "a.md", "v2", time.Now())
	OpenFS("f", time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), osFS{}).Keep(root, "a.md")
	items, _ := List("f", "a.md")
	if len(items) != 2 || items[0].At.Month() != 2 {
		t.Fatalf("%+v", items)
	}
	b, _ := os.ReadFile(items[0].TrashPath)
	if string(b) != "v2" {
		t.Fatal(string(b))
	}
}

func TestTrash_NestedPathAndUnicode(t *testing.T) {
	root := setup(t)
	put(t, root, "clients/café/brief ü.md", "x", time.Now())
	tp, err := Open("f", time.Now()).Take(root, "clients/café/brief ü.md")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(tp); string(b) != "x" {
		t.Fatal("unicode path copy")
	}
	items, _ := List("f", "")
	if len(items) != 1 || items[0].Path != "clients/café/brief ü.md" {
		t.Fatalf("%+v", items)
	}
	if sz, _ := Size("f"); sz != 1 {
		t.Fatalf("size %d", sz)
	}
}
