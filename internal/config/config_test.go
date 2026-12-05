package config

import (
	"reflect"
	"testing"
)

func TestConfigRoundTrip(t *testing.T) {
	t.Setenv("BRIDGET_HOME", t.TempDir())
	if _, err := Load(); err != ErrNotLinked {
		t.Fatalf("missing config: %v", err)
	}
	in := Config{Server: "https://example.com", ContextHost: "context.example.com", Folder: "/x", FolderID: "id", Label: "Folder", Releases: "https://r/dev/", Env: "dev", TrashKeepDays: 7, ExtraSkillDirs: []string{"/s"}, AntigravitySkillOffered: true}
	if err := Save(in); err != nil {
		t.Fatal(err)
	}
	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	in.Schema = 1
	if !reflect.DeepEqual(got, in) {
		t.Fatalf("got %+v want %+v", got, in)
	}
	if got.KeepDays() != 30 {
		t.Fatalf("keep days floor: %d", got.KeepDays())
	}
}
