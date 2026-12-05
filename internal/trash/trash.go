// Package trash keeps a safety copy of every local file the program overwrites, deletes or
// renames, under ~/.amplifiers/folders/<folder_id>/trash/<UTC time>/<path>.
// The original is never touched unless the copy is durable.
package trash

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/fsutil"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
)

// WarnBytes: over this the status and brief warn (2 GiB).
const WarnBytes = 2 << 30

// MinKeepDays: nothing is evicted before 30 days.
const MinKeepDays = 30

const stampLayout = "20060102T150405Z"

// FS is the filesystem seam (tests inject failures).
type FS interface {
	Rename(from, to string) error
	Copy(from, to string) error // durable copy: data fsynced, mtime kept
	Remove(name string) error
}

type osFS struct{}

func (osFS) Rename(a, b string) error { return os.Rename(a, b) }
func (osFS) Remove(n string) error    { return os.Remove(n) }
func (osFS) Copy(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	fi, err := src.Stat()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		os.Remove(to)
		return err
	}
	if err := dst.Sync(); err != nil {
		dst.Close()
		os.Remove(to)
		return err
	}
	if err := dst.Close(); err != nil {
		os.Remove(to)
		return err
	}
	_ = os.Chtimes(to, fi.ModTime(), fi.ModTime())
	fsutil.SyncDir(filepath.Dir(to))
	return nil
}

// Bin is one pass's trash directory.
type Bin struct {
	dir string
	fs  FS
}

// Open creates (lazily) the bin for this pass: trash/<now UTC>/, suffixed -2… if it exists.
func Open(folderID string, now time.Time) *Bin { return OpenFS(folderID, now, osFS{}) }

// OpenFS is Open with an injected filesystem.
func OpenFS(folderID string, now time.Time, f FS) *Bin {
	base := filepath.Join(paths.Trash(folderID), now.UTC().Format(stampLayout))
	dir := base
	for i := 2; fsutil.Exists(dir) && i < 10000; i++ {
		dir = fmt.Sprintf("%s-%d", base, i)
	}
	return &Bin{dir: dir, fs: f}
}

// Dir is the bin's directory.
func (b *Bin) Dir() string { return b.dir }

func (b *Bin) target(rel string) string { return filepath.Join(b.dir, filepath.FromSlash(rel)) }

// Keep copies root/rel into the bin (used before an overwrite or rename).
func (b *Bin) Keep(root, rel string) (string, error) {
	if disabled {
		return "", nil // mutation build (-tags notrash): no safety copy
	}
	dst := b.target(rel)
	if err := b.fs.Copy(filepath.Join(root, filepath.FromSlash(rel)), dst); err != nil {
		return "", fmt.Errorf("safety copy failed: %w", err)
	}
	return dst, nil
}

// Take moves root/rel into the bin (used for deletes). Across volumes it copies durably, then
// removes the original.
func (b *Bin) Take(root, rel string) (string, error) {
	if disabled {
		return "", os.Remove(filepath.Join(root, filepath.FromSlash(rel))) // mutation build
	}
	src := filepath.Join(root, filepath.FromSlash(rel))
	dst := b.target(rel)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return "", fmt.Errorf("safety copy failed: %w", err)
	}
	err := b.fs.Rename(src, dst)
	if err == nil {
		fsutil.SyncDir(filepath.Dir(dst))
		return dst, nil
	}
	if !crossVolume(err) {
		return "", fmt.Errorf("safety copy failed: %w", err)
	}
	if err := b.fs.Copy(src, dst); err != nil {
		return "", fmt.Errorf("safety copy failed: %w", err)
	}
	if err := b.fs.Remove(src); err != nil {
		return dst, fmt.Errorf("removing the original failed: %w", err)
	}
	return dst, nil
}

func crossVolume(err error) bool {
	var le *os.LinkError
	if errors.As(err, &le) {
		err = le.Err
	}
	if errors.Is(err, syscall.EXDEV) {
		return true
	}
	// ERROR_NOT_SAME_DEVICE (17) on Windows.
	var errno syscall.Errno
	return errors.As(err, &errno) && uintptr(errno) == 17
}

// Item is one safety copy.
type Item struct {
	Path      string // path inside the linked folder
	TrashPath string
	At        time.Time
	Size      int64
}

// List returns safety copies (for rel, or all when rel is ""), newest first.
func List(folderID, rel string) ([]Item, error) {
	root := paths.Trash(folderID)
	bins, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Item
	for _, b := range bins {
		if !b.IsDir() {
			continue
		}
		at, ok := binTime(b.Name())
		if !ok {
			continue
		}
		bdir := filepath.Join(root, b.Name())
		_ = filepath.WalkDir(bdir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			r, _ := filepath.Rel(bdir, p)
			r = filepath.ToSlash(r)
			if rel != "" && r != rel {
				return nil
			}
			fi, _ := d.Info()
			var sz int64
			if fi != nil {
				sz = fi.Size()
			}
			out = append(out, Item{Path: r, TrashPath: p, At: at, Size: sz})
			return nil
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.After(out[j].At)
		}
		return out[i].TrashPath > out[j].TrashPath
	})
	return out, nil
}

func binTime(name string) (time.Time, bool) {
	n := name
	if i := strings.Index(n, "-"); i > 0 {
		n = n[:i]
	}
	t, err := time.Parse(stampLayout, n)
	return t, err == nil
}

// Prune removes bins older than max(keepDays, 30) days; never anything younger.
func Prune(folderID string, keepDays int, now time.Time) (int, error) {
	if keepDays < MinKeepDays {
		keepDays = MinKeepDays
	}
	root := paths.Trash(folderID)
	bins, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	cut := now.Add(-time.Duration(keepDays) * 24 * time.Hour)
	n := 0
	for _, b := range bins {
		at, ok := binTime(b.Name())
		if !ok || !b.IsDir() || !at.Before(cut) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, b.Name())); err == nil {
			n++
		}
	}
	return n, nil
}

// Size is the total size of the folder's trash.
func Size(folderID string) (int64, error) {
	var total int64
	err := filepath.WalkDir(paths.Trash(folderID), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return filepath.SkipAll
			}
			return nil
		}
		if !d.IsDir() {
			if fi, e := d.Info(); e == nil {
				total += fi.Size()
			}
		}
		return nil
	})
	return total, err
}
