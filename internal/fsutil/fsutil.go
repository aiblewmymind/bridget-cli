// Package fsutil holds small filesystem helpers shared by every package that writes files.
package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

// WriteAtomic writes data to path through a temp file in the same directory: write, fsync,
// rename. On Windows a rename blocked by a sharing violation is retried 5 times, 50 ms apart.
func WriteAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil && runtime.GOOS != "windows" {
		return err
	}
	if err := Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	SyncDir(dir)
	return nil
}

// Rename renames, retrying on Windows sharing violations.
func Rename(from, to string) error {
	var err error
	for i := 0; i < 6; i++ {
		err = os.Rename(from, to)
		if err == nil || runtime.GOOS != "windows" {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
	return err
}

// SyncDir fsyncs a directory where the platform allows it (best effort).
func SyncDir(dir string) {
	if runtime.GOOS == "windows" {
		return
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

// Exists reports whether path exists (any type, symlinks not followed).
// An error other than "not found" (permission denied, …) counts as existing, so callers that
// refuse to overwrite stay conservative; ENOTDIR (a parent is a file) can't hold a file.
func Exists(path string) bool {
	_, err := os.Lstat(path)
	if err == nil {
		return true
	}
	return !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR)
}

func dirOf(p string) string { return filepath.Dir(p) }
