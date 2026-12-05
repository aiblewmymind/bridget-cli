//go:build windows

package scan

import (
	"io/fs"
	"path/filepath"
	"strings"
	"syscall"
)

const defaultCaseInsensitive = true

// Cloud-only file attributes (OneDrive Files-On-Demand and other cloud filter drivers).
const (
	attrRecallOnDataAccess = 0x400000
	attrRecallOnOpen       = 0x40000
	attrOffline            = 0x1000
	attrReparsePoint       = 0x400
)

// DefaultAttr reads placeholder state from the file attributes and reparse tag only (never
// opening the file, so nothing is downloaded). Find is replaceable in tests.
type DefaultAttr struct {
	Find func(path string) (attrs uint32, reparseTag uint32, err error)
}

func findFirst(p string) (uint32, uint32, error) {
	// Past MAX_PATH the Win32 API needs the \\?\ prefix (review M-a).
	if len(p) >= 248 && !strings.HasPrefix(p, `\\?\`) && filepath.IsAbs(p) {
		if strings.HasPrefix(p, `\\`) {
			p = `\\?\UNC\` + p[2:]
		} else {
			p = `\\?\` + p
		}
	}
	u, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return 0, 0, err
	}
	var d syscall.Win32finddata
	h, err := syscall.FindFirstFile(u, &d)
	if err != nil {
		return 0, 0, err
	}
	syscall.FindClose(h)
	return d.FileAttributes, d.Reserved0, nil
}

func (a DefaultAttr) info(p string, fi fs.FileInfo) (uint32, uint32) {
	find := a.Find
	if find == nil {
		find = findFirst
	}
	attrs, tag, err := find(p)
	if err != nil {
		if d, ok := fi.Sys().(*syscall.Win32FileAttributeData); ok {
			return d.FileAttributes, 0
		}
		return 0, 0
	}
	return attrs, tag
}

// IsPlaceholder: the data isn't on this computer (recall or offline attributes).
func (a DefaultAttr) IsPlaceholder(p string, fi fs.FileInfo) bool {
	attrs, _ := a.info(p, fi)
	return attrs&(attrRecallOnDataAccess|attrRecallOnOpen|attrOffline) != 0
}

// IsCloudFile: a cloud-drive reparse point (data local when IsPlaceholder is false).
func (a DefaultAttr) IsCloudFile(p string, fi fs.FileInfo) bool {
	attrs, tag := a.info(p, fi)
	return attrs&attrReparsePoint != 0 && IsCloudTag(tag)
}
