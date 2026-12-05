// Package canon spells a folder path the way link stores it: symlinks resolved, each component
// in its real on-disk letter case, NFC.
package canon

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// Path returns the canonical form of an existing path.
func Path(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	vol := filepath.VolumeName(real)
	if len(vol) == 2 && vol[1] == ':' {
		vol = strings.ToUpper(vol) // Windows: c:\ and C:\ are one drive (review M7)
	}
	rest := strings.TrimPrefix(real[len(vol):], string(filepath.Separator))
	cur := vol + string(filepath.Separator)
	if rest != "" {
		for _, c := range strings.Split(rest, string(filepath.Separator)) {
			cur = filepath.Join(cur, realCase(cur, c))
		}
	}
	return norm.NFC.String(cur), nil
}

// realCase returns name as its parent directory spells it (exact match first, then a
// case-insensitive one); name itself when the parent can't be listed.
func realCase(parent, name string) string {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return name
	}
	nfc := norm.NFC.String(name)
	for _, e := range entries {
		if norm.NFC.String(e.Name()) == nfc {
			return e.Name()
		}
	}
	for _, e := range entries {
		if strings.EqualFold(norm.NFC.String(e.Name()), nfc) {
			return e.Name()
		}
	}
	return name
}

// Same compares two canonical paths (case-insensitively on case-insensitive systems is the
// caller's concern: both sides are already in on-disk case, so plain equality suffices).
func Same(a, b string) bool { return filepath.Clean(a) == filepath.Clean(b) }
