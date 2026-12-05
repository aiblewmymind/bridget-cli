//go:build windows

package fsutil

import (
	"errors"

	"golang.org/x/sys/windows"
)

// RenameNoReplace moves tmp to target with MoveFileEx without MOVEFILE_REPLACE_EXISTING, so an
// existing target is never overwritten.
func RenameNoReplace(tmp, target string) error {
	from, err := windows.UTF16PtrFromString(tmp)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	err = windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) || errors.Is(err, windows.ERROR_FILE_EXISTS) {
		return ErrExists
	}
	return err
}
