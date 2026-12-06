//go:build darwin

package agent

import (
	"path/filepath"
	"strings"

	"github.com/aiblewmymind/bridget-cli/internal/paths"
)

// protectedFolders names the privacy-protected folders (TCC) that root lies in: a read of
// one can block on an unanswered privacy prompt, so the loop probes it first.
func protectedFolders(root string) []string {
	home := paths.Home()
	for _, f := range []struct{ rel, name string }{
		{"Documents", "Documents"},
		{"Desktop", "Desktop"},
		{"Downloads", "Downloads"},
		{filepath.Join("Library", "Mobile Documents"), "iCloud Drive"},
	} {
		if within(filepath.Join(home, f.rel), root) {
			return []string{f.name}
		}
	}
	return nil
}

// within reports whether p is dir or under it.
func within(dir, p string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(p))
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
