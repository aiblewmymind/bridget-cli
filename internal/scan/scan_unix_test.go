//go:build !windows

package scan

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/aiblewmymind/bridget-cli/internal/state"
)

// The placeholder check runs before the irregular-file filter (review C2): an irregular entry
// the attribute reader calls a placeholder is kept as a placeholder; any other irregular entry
// is unreadable, never absent.
func TestScan_IrregularPlaceholderCheckedFirst(t *testing.T) {
	root := t.TempDir()
	for _, n := range []string{"cloud.md", "pipe.md"} {
		if err := syscall.Mkfifo(filepath.Join(root, n), 0o644); err != nil {
			t.Skip("no fifo")
		}
	}
	prev := state.New("f")
	fi, _ := os.Lstat(filepath.Join(root, "cloud.md"))
	prev.Files["cloud.md"] = state.Entry{Source: state.SourceGit, LocalHash: "h", Size: fi.Size(), MtimeNs: fi.ModTime().UnixNano()}
	s := run(t, Options{Root: root, Prev: prev, Attr: fakeAttr{map[string]bool{"cloud.md": true}}})
	if !s.Files["cloud.md"].Placeholder || s.Files["cloud.md"].Kind != KindText {
		t.Fatalf("cloud: %+v", s.Files["cloud.md"])
	}
	if s.Files["pipe.md"].SkipReason != "unreadable" {
		t.Fatalf("pipe: %+v", s.Files["pipe.md"])
	}
}

func TestScan_UnreadableListed(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	root := t.TempDir()
	write(t, root, "sub/x.md", "x")
	write(t, root, "y.md", "y")
	os.Chmod(filepath.Join(root, "y.md"), 0)
	os.Chmod(filepath.Join(root, "sub"), 0)
	defer os.Chmod(filepath.Join(root, "sub"), 0o755)
	defer os.Chmod(filepath.Join(root, "y.md"), 0o644)
	s := run(t, Options{Root: root})
	if s.Files["y.md"].SkipReason != "unreadable" || !s.IsUnreadable("sub/x.md") {
		t.Fatalf("%+v %v", s.Files["y.md"], s.IsUnreadable("sub/x.md"))
	}
}
