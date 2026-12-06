//go:build !darwin

package agent

import "testing"

func TestProtectedFoldersOnlyOnMac(t *testing.T) {
	if got := protectedFolders(t.TempDir()); got != nil {
		t.Fatalf("got %v", got)
	}
}
