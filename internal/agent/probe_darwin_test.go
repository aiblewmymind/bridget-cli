//go:build darwin

package agent

import (
	"path/filepath"
	"reflect"
	"testing"
)

func TestProtectedFolders(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BRIDGET_USER_HOME", home)
	cases := map[string][]string{
		filepath.Join(home, "Documents"):                                {"Documents"},
		filepath.Join(home, "Documents", "Work"):                        {"Documents"},
		filepath.Join(home, "Desktop", "x"):                             {"Desktop"},
		filepath.Join(home, "Downloads"):                                {"Downloads"},
		filepath.Join(home, "Library", "Mobile Documents", "com~apple"): {"iCloud Drive"},
		filepath.Join(home, "Projects", "ctx"):                          nil,
		filepath.Join(home, "DocumentsOld"):                             nil,
		home:                                                            nil,
	}
	for root, want := range cases {
		if got := protectedFolders(root); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, want %v", root, got, want)
		}
	}
}
