package agent

import (
	"context"
	"os"
	"testing"

	"github.com/aiblewmymind/bridget-cli/internal/paths"
	"github.com/aiblewmymind/bridget-cli/internal/state"
)

func TestStoreDocumentsChangedAt(t *testing.T) {
	t.Setenv("BRIDGET_HOME", t.TempDir())
	ctx := context.Background()
	// No state yet: nothing is created.
	if err := StoreDocumentsChangedAt(ctx, "fid", "s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(paths.FolderState("fid")); !os.IsNotExist(err) {
		t.Fatalf("state created: %v", err)
	}
	st := state.New("fid")
	st.FolderID = "fid"
	st.HeadVersion = "h1"
	if err := os.MkdirAll(paths.FolderDir("fid"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := state.Save(paths.FolderState("fid"), st); err != nil {
		t.Fatal(err)
	}
	if err := StoreDocumentsChangedAt(ctx, "fid", "s2"); err != nil {
		t.Fatal(err)
	}
	got, err := state.Load(paths.FolderState("fid"))
	if err != nil || got.DocumentsChangedAt != "s2" || got.HeadVersion != "h1" {
		t.Fatalf("state %+v err %v", got, err)
	}
}
