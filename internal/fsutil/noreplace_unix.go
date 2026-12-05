//go:build !windows

package fsutil

import (
	"errors"
	"os"
)

// RenameNoReplace moves tmp to target only if target doesn't exist: a hard link fails when the
// target exists, so a file created there meanwhile is never overwritten. Filesystems without
// hard links fall back to a check-then-rename.
func RenameNoReplace(tmp, target string) error {
	err := os.Link(tmp, target)
	if err == nil {
		_ = os.Remove(tmp)
		SyncDir(dirOf(target))
		return nil
	}
	if errors.Is(err, os.ErrExist) {
		return ErrExists
	}
	if Exists(target) {
		return ErrExists
	}
	return os.Rename(tmp, target)
}
