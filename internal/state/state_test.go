package state

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadMissingIsRecovery(t *testing.T) {
	s, err := Load(filepath.Join(t.TempDir(), "state.json"))
	if err != nil || !s.Recovery || s.Schema != 1 || s.Files == nil {
		t.Fatalf("got %+v %v", s, err)
	}
}

func TestLoadNewerSchemaErrors(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state.json")
	os.WriteFile(p, []byte(`{"schema":2,"files":{}}`), 0o600)
	if _, err := Load(p); err != ErrNewerSchema {
		t.Fatalf("want ErrNewerSchema, got %v", err)
	}
}

func TestSaveIsAtomic(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "state.json")
	s := New("f")
	s.Recovery = false
	s.Files["a.md"] = Entry{Source: SourceGit, Base: "abc"}
	if err := Save(p, s); err != nil {
		t.Fatal(err)
	}
	// A crashed later save leaves only a temp file; the original stays intact.
	os.WriteFile(filepath.Join(dir, ".state.json.tmp-123"), []byte("{garbage"), 0o600)
	got, err := Load(p)
	if err != nil || got.Files["a.md"].Base != "abc" || got.Recovery {
		t.Fatalf("got %+v %v", got, err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != "state.json" && e.Name() != ".state.json.tmp-123" {
			t.Fatalf("stray file %s", e.Name())
		}
	}
}
