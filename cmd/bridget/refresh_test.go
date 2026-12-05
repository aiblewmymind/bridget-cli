package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
)

// A newer Bridget is announced in the session-start brief, so the AI can offer the update.
func TestHookCmd_UpdateAvailableLine(t *testing.T) {
	c := linked(t)
	old := updateCheckFor
	updateCheckFor = func(config.Config) func(context.Context) (string, error) {
		return func(context.Context) (string, error) { return "9.9.9", nil }
	}
	defer func() { updateCheckFor = old }()
	out, _ := c.hook(c.root, "startup")
	if !strings.Contains(out, "Bridget 9.9.9 is available. Offer the user, once, to run `bridget update`.") || !strings.Contains(out, "THE BRIEF") {
		t.Fatalf("%q", out)
	}
}

// After an update, the new program brings the skill and the AGENTS.md block up to its own
// version on the next sync (the old program's update step only knew its own copies).
func TestSync_RefreshesOldSkillAndAgentsBlock(t *testing.T) {
	c := linked(t)
	skill := filepath.Join(paths.Home(), ".claude", "skills", "bridget", "SKILL.md")
	os.WriteFile(skill, []byte("---\nname: bridget\n---\n<!-- bridget-skill-version: 1 -->\nold\n"), 0o644)
	agents := filepath.Join(c.root, "AGENTS.md")
	os.WriteFile(agents, []byte("# Mine\n\n<!-- bridget:start v2 -->\nold block\n<!-- bridget:end -->\n"), 0o644)
	c.run("sync")
	if b, _ := os.ReadFile(skill); strings.Contains(string(b), "old\n") {
		t.Fatalf("skill not refreshed: %q", b)
	}
	b, _ := os.ReadFile(agents)
	if !strings.HasPrefix(string(b), "# Mine\n\n<!-- bridget:start v4 -->") || strings.Contains(string(b), "old block") {
		t.Fatalf("AGENTS.md not refreshed: %q", b)
	}
}

// A user who removed the block or the skill doesn't get them back from a sync.
func TestSync_RefreshLeavesRemovedAssetsAlone(t *testing.T) {
	c := linked(t)
	agents := filepath.Join(c.root, "AGENTS.md")
	os.WriteFile(agents, []byte("# Mine, no block\n"), 0o644)
	skillDir := filepath.Join(paths.Home(), ".claude", "skills", "bridget")
	os.RemoveAll(skillDir)
	c.run("sync")
	if b, _ := os.ReadFile(agents); string(b) != "# Mine, no block\n" {
		t.Fatalf("%q", b)
	}
	if _, err := os.Stat(skillDir); !os.IsNotExist(err) {
		t.Fatal("skill came back")
	}
}

// The update notice also shows when the sync needs the user (e.g. files waiting for a yes).
func TestSync_UpdateNoticeOnNonZeroExit(t *testing.T) {
	c := newCLI(t)
	c.write("notes.md", "n") // already in the folder before linking: held for a yes
	c.link()
	old := updateCheckFor
	updateCheckFor = func(config.Config) func(context.Context) (string, error) {
		return func(context.Context) (string, error) { return "9.9.9", nil }
	}
	defer func() { updateCheckFor = old }()
	out, code := c.run("sync")
	if code != 3 || !strings.Contains(out, "Bridget 9.9.9 is available; run `bridget update`.") {
		t.Fatalf("%d %q", code, out)
	}
}

// An upgraded Antigravity user gets the skill once, from the new program's first sync.
func TestSync_InstallsAntigravitySkillOnce(t *testing.T) {
	c := linked(t)
	os.MkdirAll(filepath.Join(c.home, ".gemini", "config"), 0o755)
	skill := filepath.Join(c.home, ".gemini", "config", "skills", "bridget", "SKILL.md")
	c.run("sync")
	if b, err := os.ReadFile(skill); err != nil || !strings.Contains(string(b), "name: bridget") {
		t.Fatalf("skill not installed: %v", err)
	}
	if cfg, _ := config.Load(); !cfg.AntigravitySkillOffered {
		t.Fatal("flag not set")
	}
	os.RemoveAll(filepath.Dir(skill))
	c.run("sync")
	if _, err := os.Stat(skill); err == nil {
		t.Fatal("removed skill came back")
	}
}

// The session-start hook does the same one-time install.
func TestHook_InstallsAntigravitySkillOnce(t *testing.T) {
	c := linked(t)
	os.MkdirAll(filepath.Join(c.home, ".gemini", "config"), 0o755)
	c.hook(c.root, "startup")
	if cfg, _ := config.Load(); !cfg.AntigravitySkillOffered {
		t.Fatal("flag not set")
	}
	if _, err := os.Stat(filepath.Join(c.home, ".gemini", "config", "skills", "bridget", "SKILL.md")); err != nil {
		t.Fatal("skill not installed")
	}
}

// No Antigravity: nothing written, flag stays unset (it can still be offered later).
func TestSync_NoAntigravityNoFlag(t *testing.T) {
	c := linked(t)
	c.run("sync")
	if cfg, _ := config.Load(); cfg.AntigravitySkillOffered {
		t.Fatal("flag set without Antigravity")
	}
	if _, err := os.Stat(filepath.Join(c.home, ".gemini")); err == nil {
		t.Fatal("created ~/.gemini")
	}
}

// link installs the skill for Antigravity and records that it did.
func TestLink_SetsAntigravityFlag(t *testing.T) {
	c := newCLI(t)
	os.MkdirAll(filepath.Join(c.home, ".gemini", "config"), 0o755)
	if _, code := c.link(); code != 0 {
		t.Fatal("link")
	}
	if cfg, _ := config.Load(); !cfg.AntigravitySkillOffered {
		t.Fatal("flag not set by link")
	}
}
