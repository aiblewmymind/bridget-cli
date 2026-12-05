//go:build !darwin && !windows

package scan

import "io/fs"

const defaultCaseInsensitive = false

// DefaultAttr: no placeholder mechanism is detected on this platform.
type DefaultAttr struct{}

func (DefaultAttr) IsPlaceholder(string, fs.FileInfo) bool { return false }
