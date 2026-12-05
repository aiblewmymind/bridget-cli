package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/install"
)

func skillFile(dir string) string { return filepath.Join(dir, "bridget", "SKILL.md") }

func TestSkillInstallWritesAndRecords(t *testing.T) {
	c := linked(t)
	d := filepath.Join(t.TempDir(), "skills")
	out, code := c.run("skill", "install", "--dir", d)
	if code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	b, err := os.ReadFile(skillFile(d))
	if err != nil || !strings.Contains(string(b), "name: bridget") {
		t.Fatalf("not written: %v", err)
	}
	cfg, _ := config.Load()
	want, _ := canonAllowMissing(d)
	if len(cfg.ExtraSkillDirs) != 1 || cfg.ExtraSkillDirs[0] != want {
		t.Fatalf("%v want %s", cfg.ExtraSkillDirs, want)
	}
	if cfg.Folder == "" || cfg.FolderID == "" {
		t.Fatal("other fields lost")
	}
}

func TestSkillInstallTwiceRecordsOnce(t *testing.T) {
	c := linked(t)
	d := t.TempDir()
	c.run("skill", "install", "--dir", d)
	if _, code := c.run("skill", "install", "--dir", d); code != 0 {
		t.Fatal(code)
	}
	cfg, _ := config.Load()
	if len(cfg.ExtraSkillDirs) != 1 {
		t.Fatalf("%v", cfg.ExtraSkillDirs)
	}
}

func TestSkillInstallRefusesInsideLinkedFolder(t *testing.T) {
	c := linked(t)
	sub := filepath.Join(c.root, "sub")
	os.MkdirAll(sub, 0o755)
	link := filepath.Join(t.TempDir(), "ln")
	if err := os.Symlink(sub, link); err != nil {
		t.Skip("no symlinks")
	}
	t.Chdir(filepath.Dir(c.root))
	rel := filepath.Base(c.root)
	for name, d := range map[string]string{"self": c.root, "sub": sub, "new sub": filepath.Join(sub, "new"), "relative": rel, "symlink": link} {
		out, code := c.run("skill", "install", "--dir", d)
		if code != 2 || out == "" {
			t.Fatalf("%s: code %d %q", name, code, out)
		}
	}
	for _, p := range []string{c.root, sub, filepath.Join(sub, "new")} {
		if _, err := os.Stat(filepath.Join(p, "bridget")); err == nil {
			t.Fatalf("wrote into %s", p)
		}
	}
	if cfg, _ := config.Load(); len(cfg.ExtraSkillDirs) != 0 {
		t.Fatal("recorded a refused dir")
	}
}

func TestSkillInstallNotLinked(t *testing.T) {
	c := newCLI(t)
	out, code := c.run("skill", "install", "--dir", t.TempDir())
	if code != 8 || !strings.Contains(out, "Bridget isn't set up on this computer.") {
		t.Fatalf("%d %q", code, out)
	}
}

func TestRefreshUpdatesExtraDirsButNotRemoved(t *testing.T) {
	newCLI(t)
	old := t.TempDir()
	gone := t.TempDir()
	os.MkdirAll(filepath.Join(old, "bridget"), 0o755)
	os.WriteFile(skillFile(old), []byte("name: bridget\n<!-- bridget-skill-version: 1 -->"), 0o644)
	if err := install.Refresh("", "", []string{old, gone}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(skillFile(old))
	if got := fmt.Sprintf("bridget-skill-version: %d", install.SkillVersion()); !strings.Contains(string(b), got) {
		t.Fatalf("not refreshed: %q", b)
	}
	if _, err := os.Stat(skillFile(gone)); err == nil {
		t.Fatal("recreated a removed skill")
	}
}

func TestUnlinkRemovesExtraDirSkills(t *testing.T) {
	c := linked(t)
	d := t.TempDir()
	c.run("skill", "install", "--dir", d)
	foreign := t.TempDir()
	os.MkdirAll(filepath.Join(foreign, "bridget"), 0o755)
	os.WriteFile(skillFile(foreign), []byte("someone else's"), 0o644)
	cfg, _ := config.Load()
	cfg.ExtraSkillDirs = append(cfg.ExtraSkillDirs, foreign)
	config.Save(cfg)
	if _, code := c.run("unlink"); code != 0 {
		t.Fatal(code)
	}
	if _, err := os.Stat(filepath.Join(d, "bridget")); err == nil {
		t.Fatal("extra skill left")
	}
	if _, err := os.Stat(skillFile(foreign)); err != nil {
		t.Fatal("removed a folder that isn't ours")
	}
}

func TestSkillInstallRefusesParentWhenLinkedFolderIsNamedBridget(t *testing.T) {
	c := newCLI(t)
	parent := t.TempDir()
	c.root = filepath.Join(parent, "bridget")
	os.MkdirAll(c.root, 0o755)
	c.srv.BriefText = "B"
	if _, code := c.link(); code != 0 {
		t.Fatal("link")
	}
	out, code := c.run("skill", "install", "--dir", parent)
	if code != 2 || out == "" {
		t.Fatalf("%d %q", code, out)
	}
	if _, err := os.Stat(filepath.Join(c.root, "SKILL.md")); err == nil {
		t.Fatal("wrote into the linked folder")
	}
}

func TestSkillInstallRefusesFileAndDanglingSymlink(t *testing.T) {
	c := linked(t)
	d := t.TempDir()
	f := filepath.Join(d, "afile")
	os.WriteFile(f, []byte("x"), 0o644)
	cases := map[string]string{"file": f}
	dangling := filepath.Join(d, "dangling")
	if err := os.Symlink(filepath.Join(d, "nowhere"), dangling); err == nil {
		cases["dangling"] = dangling // no symlinks (Windows without the privilege): file case only
	}
	for name, p := range cases {
		out, code := c.run("skill", "install", "--dir", p)
		if code != 2 || out == "" {
			t.Fatalf("%s: %d %q", name, code, out)
		}
	}
}

// caseInsensitiveTemp reports whether the temp filesystem ignores letter case (macOS and
// Windows defaults).
func caseInsensitiveTemp(t *testing.T) bool {
	t.Helper()
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, "Ab"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(filepath.Join(d, "aB"))
	return err == nil
}

// linkAt links the folder at root (created, holding mine.md) and returns the CLI.
func linkAt(t *testing.T, root string) *cli {
	t.Helper()
	c := newCLI(t)
	c.root = root
	os.MkdirAll(root, 0o755)
	os.WriteFile(filepath.Join(root, "mine.md"), []byte("mine\n"), 0o644)
	c.srv.BriefText = "B"
	if out, code := c.link(); code != 0 {
		t.Fatalf("link: %d %s", code, out)
	}
	return c
}

// refusedAndUnlinkSafe checks skill install --dir dir is refused, writes nothing, records
// nothing, and that a later unlink leaves the linked folder and mine.md in place.
func refusedAndUnlinkSafe(t *testing.T, c *cli, dir, want string) {
	t.Helper()
	out, code := c.run("skill", "install", "--dir", dir)
	if code != 2 || !strings.Contains(out, want) {
		t.Fatalf("not refused with %q: %d %q", want, code, out)
	}
	if _, err := os.Stat(filepath.Join(c.root, "SKILL.md")); err == nil {
		t.Fatal("wrote SKILL.md into the linked folder")
	}
	if _, err := os.Stat(skillFile(dir)); err == nil {
		t.Fatal("wrote <dir>/bridget/SKILL.md")
	}
	if cfg, _ := config.Load(); len(cfg.ExtraSkillDirs) != 0 {
		t.Fatalf("recorded a refused dir: %v", cfg.ExtraSkillDirs)
	}
	if _, code := c.run("unlink"); code != 0 {
		t.Fatal("unlink")
	}
	if b, err := os.ReadFile(filepath.Join(c.root, "mine.md")); err != nil || string(b) != "mine\n" {
		t.Fatalf("linked folder damaged: %v", err)
	}
}

// Case-insensitive disk: the linked folder is <parent>/Bridget and --dir is <parent>, so
// <parent>/bridget IS the linked folder.
func TestSkillInstallRefusesMixedCaseLinkedFolder(t *testing.T) {
	if !caseInsensitiveTemp(t) {
		t.Skip("temp filesystem is case-sensitive")
	}
	parent := t.TempDir()
	c := linkAt(t, filepath.Join(parent, "Bridget"))
	refusedAndUnlinkSafe(t, c, parent, "inside your shared folder")
}

// Same route spelled in the exact case: runs on every filesystem.
func TestSkillInstallRefusesExactCaseLinkedFolder(t *testing.T) {
	parent := t.TempDir()
	c := linkAt(t, filepath.Join(parent, "bridget"))
	refusedAndUnlinkSafe(t, c, parent, "inside your shared folder")
}

// A linked folder below <dir>/bridget: writing <dir>/bridget would put the skill above it and
// unlink would remove that parent.
func TestSkillInstallRefusesNestedLinkedFolder(t *testing.T) {
	parent := t.TempDir()
	c := linkAt(t, filepath.Join(parent, "bridget", "notes"))
	refusedAndUnlinkSafe(t, c, parent, "which holds your shared folder")
}

func TestSkillInstallRefusesNestedMixedCaseLinkedFolder(t *testing.T) {
	if !caseInsensitiveTemp(t) {
		t.Skip("temp filesystem is case-sensitive")
	}
	parent := t.TempDir()
	c := linkAt(t, filepath.Join(parent, "BRIDGET", "notes"))
	refusedAndUnlinkSafe(t, c, parent, "which holds your shared folder")
}

// A user's own folder named bridget under --dir is never written into.
func TestSkillInstallRefusesForeignBridgetFolder(t *testing.T) {
	c := linked(t)
	cases := map[string]map[string]string{
		"other file":    {"notes.txt": "mine"},
		"foreign skill": {"SKILL.md": "---\nname: something-else\n---\n"},
		"skill + other": {"SKILL.md": "---\nname: bridget\n---\n<!-- bridget-skill-version: 1 -->\n", "notes.txt": "mine"},
	}
	for name, files := range cases {
		d := t.TempDir()
		os.MkdirAll(filepath.Join(d, "bridget"), 0o755)
		for f, body := range files {
			os.WriteFile(filepath.Join(d, "bridget", f), []byte(body), 0o644)
		}
		out, code := c.run("skill", "install", "--dir", d)
		if code != 2 || !strings.Contains(out, "isn't Bridget's, so Bridget left it alone") {
			t.Fatalf("%s: not refused: %d %q", name, code, out)
		}
		for f, body := range files {
			if b, err := os.ReadFile(filepath.Join(d, "bridget", f)); err != nil || string(b) != body {
				t.Fatalf("%s: %s changed: %q %v", name, f, b, err)
			}
		}
	}
	if cfg, _ := config.Load(); len(cfg.ExtraSkillDirs) != 0 {
		t.Fatalf("recorded a refused dir: %v", cfg.ExtraSkillDirs)
	}
}

func TestSkillInstallRefusesForeignMixedCaseBridgetFolder(t *testing.T) {
	if !caseInsensitiveTemp(t) {
		t.Skip("temp filesystem is case-sensitive")
	}
	c := linked(t)
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, "Bridget"), 0o755)
	os.WriteFile(filepath.Join(d, "Bridget", "notes.txt"), []byte("mine"), 0o644)
	if out, code := c.run("skill", "install", "--dir", d); code != 2 || out == "" {
		t.Fatalf("not refused: %d %q", code, out)
	}
	if _, err := os.Stat(filepath.Join(d, "Bridget", "SKILL.md")); err == nil {
		t.Fatal("wrote into the user's folder")
	}
}

// Our own earlier install is still re-installable (refresh in place).
func TestSkillInstallOverOwnSkill(t *testing.T) {
	c := linked(t)
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, "bridget"), 0o755)
	os.WriteFile(skillFile(d), []byte("---\nname: bridget\n---\n<!-- bridget-skill-version: 1 -->\n"), 0o644)
	if out, code := c.run("skill", "install", "--dir", d); code != 0 {
		t.Fatalf("%d %q", code, out)
	}
}

// unlink removes only our SKILL.md; a user file in the same bridget folder survives.
func TestUnlinkKeepsUserFileInBridgetFolder(t *testing.T) {
	c := linked(t)
	d := t.TempDir()
	if _, code := c.run("skill", "install", "--dir", d); code != 0 {
		t.Fatal("install")
	}
	user := filepath.Join(d, "bridget", "mine.txt")
	os.WriteFile(user, []byte("mine"), 0o644)
	if _, code := c.run("unlink"); code != 0 {
		t.Fatal("unlink")
	}
	if _, err := os.Stat(skillFile(d)); err == nil {
		t.Fatal("our SKILL.md left")
	}
	if b, err := os.ReadFile(user); err != nil || string(b) != "mine" {
		t.Fatalf("user file lost: %v", err)
	}
}

// An AI that quotes the path passes a literal ~.
func TestSkillInstallExpandsTilde(t *testing.T) {
	c := linked(t)
	t.Chdir(t.TempDir()) // an unexpanded ~ would land here, not in the repo
	out, code := c.run("skill", "install", "--dir", "~/.cursor/skills")
	if code != 0 {
		t.Fatalf("%d %q", code, out)
	}
	if _, err := os.Stat(skillFile(filepath.Join(c.home, ".cursor", "skills"))); err != nil {
		t.Fatalf("not written under home: %v", err)
	}
}

func TestSkillInstallDirHelp(t *testing.T) {
	out, _ := newCLI(t).run("skill", "install", "--help")
	if !strings.Contains(out, "the folder that holds skill folders (Bridget's goes in <dir>/bridget)") {
		t.Fatalf("%q", out)
	}
}
