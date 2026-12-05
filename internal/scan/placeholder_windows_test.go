//go:build windows

package scan

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/aiblewmymind/bridget-cli/internal/state"
)

func TestWindowsAttr_CloudPlaceholderAndHydrated(t *testing.T) {
	root := t.TempDir()
	for _, n := range []string{"evicted.md", "hydrated.md", "plain.md"} {
		os.WriteFile(filepath.Join(root, n), []byte("x"), 0o644)
	}
	a := DefaultAttr{Find: func(p string) (uint32, uint32, error) {
		switch filepath.Base(p) {
		case "evicted.md":
			return attrReparsePoint | attrRecallOnDataAccess, 0x9000601A, nil
		case "hydrated.md":
			return attrReparsePoint, 0x9000001A, nil
		}
		return 0x20, 0, nil
	}}
	prev := state.New("f")
	fi, _ := os.Lstat(filepath.Join(root, "evicted.md"))
	prev.Files["evicted.md"] = state.Entry{Source: state.SourceGit, LocalHash: "h", Size: fi.Size(), MtimeNs: fi.ModTime().UnixNano()}
	s, err := Run(context.Background(), Options{Root: root, Attr: a, Prev: prev})
	if err != nil {
		t.Fatal(err)
	}
	if !s.Files["evicted.md"].Placeholder {
		t.Fatalf("evicted: %+v", s.Files["evicted.md"])
	}
	if s.Files["hydrated.md"].Kind != KindText || s.Files["plain.md"].Kind != KindText {
		t.Fatalf("hydrated %+v plain %+v", s.Files["hydrated.md"], s.Files["plain.md"])
	}
	if !a.IsCloudFile(filepath.Join(root, "hydrated.md"), fi) || a.IsPlaceholder(filepath.Join(root, "hydrated.md"), fi) {
		t.Fatal("hydrated cloud file")
	}
}
