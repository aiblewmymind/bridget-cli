//go:build darwin

package scan

import (
	"io/fs"
	"syscall"
)

const defaultCaseInsensitive = true

// sfDataless is SF_DATALESS: the file's data lives in the cloud (iCloud, OneDrive, Google
// Drive and Dropbox File Provider); reading it downloads it.
const sfDataless = 0x40000000

// DefaultAttr reads placeholder state from the lstat result only.
type DefaultAttr struct{}

func (DefaultAttr) IsPlaceholder(_ string, fi fs.FileInfo) bool {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Flags&sfDataless != 0
	}
	return false
}
