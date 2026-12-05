package install

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func home(t *testing.T) string {
	h := t.TempDir()
	t.Setenv("BRIDGET_USER_HOME", h)
	t.Setenv("BRIDGET_HOME", filepath.Join(h, ".amplifiers"))
	return h
}

func writeSettings(t *testing.T, content string) string {
	p := ClaudeSettings()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func read(t *testing.T, p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func ourCount(s string) int { return strings.Count(s, "hook claude-session-start") }

func TestHookMergeKeepsOtherHooks(t *testing.T) {
	home(t)
	p := writeSettings(t, `{
  "model": "opus",
  "hooks": {
    "PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "guard"}]}],
    "SessionStart": [{"hooks": [{"type": "command", "command": "other start"}]}]
  },
  "zz": 1
}`)
	if err := InstallHooks(); err != nil {
		t.Fatal(err)
	}
	s := read(t, p)
	if ourCount(s) != 1 || !strings.Contains(s, "other start") || !strings.Contains(s, `"guard"`) {
		t.Fatal(s)
	}
	if strings.Index(s, `"model"`) > strings.Index(s, `"hooks"`) || strings.Index(s, `"hooks"`) > strings.Index(s, `"zz"`) {
		t.Fatalf("key order changed:\n%s", s)
	}
	var v map[string]any
	if json.Unmarshal([]byte(s), &v) != nil {
		t.Fatal("invalid JSON")
	}
}

func TestHookIdempotent(t *testing.T) {
	home(t)
	InstallHooks()
	InstallHooks()
	if n := ourCount(read(t, ClaudeSettings())); n != 1 {
		t.Fatalf("%d entries", n)
	}
}

func TestHookWindowsForm(t *testing.T) {
	shell, cmd := Command("claude-session-start", "windows")
	if shell != "powershell" || cmd != `if (Test-Path "$env:USERPROFILE\.amplifiers\bin\bridget.exe") { & "$env:USERPROFILE\.amplifiers\bin\bridget.exe" hook claude-session-start }` {
		t.Fatal(shell, cmd)
	}
	out, _, err := merge(nil, "claude-session-start", "windows", true)
	if err != nil || !strings.Contains(string(out), `"shell": "powershell"`) {
		t.Fatalf("%s %v", out, err)
	}
}

func TestHookUnparseableSettingsUntouched(t *testing.T) {
	home(t)
	p := writeSettings(t, `{"model": "opus",`)
	err := InstallHooks()
	var me *ManualEdit
	if err == nil || !strings.Contains(err.Error(), "SessionStart") || !asManual(err, &me) {
		t.Fatalf("got %v", err)
	}
	if read(t, p) != `{"model": "opus",` {
		t.Fatal("touched")
	}
}

func asManual(err error, me **ManualEdit) bool {
	for e := err; e != nil; {
		if m, ok := e.(*ManualEdit); ok {
			*me = m
			return true
		}
		u, ok := e.(interface{ Unwrap() []error })
		if !ok {
			return false
		}
		for _, x := range u.Unwrap() {
			if asManual(x, me) {
				return true
			}
		}
		return false
	}
	return false
}

func TestHookUnexpectedShapeUntouched(t *testing.T) {
	for _, body := range []string{`{"hooks": {"SessionStart": {"x": 1}}}`, `{"hooks": {"SessionStart": [{"command": "no hooks key"}]}}`, `{"hooks": []}`} {
		home(t)
		p := writeSettings(t, body)
		if err := InstallHooks(); err == nil {
			t.Errorf("%s: want ManualEdit", body)
		}
		if read(t, p) != body {
			t.Errorf("%s: touched", body)
		}
	}
}

func TestHookMergeFollowsSymlink(t *testing.T) {
	home(t)
	dot := filepath.Join(t.TempDir(), "dotfiles", "settings.json")
	os.MkdirAll(filepath.Dir(dot), 0o755)
	os.WriteFile(dot, []byte(`{"model": "x"}`), 0o640)
	os.MkdirAll(filepath.Dir(ClaudeSettings()), 0o755)
	if err := os.Symlink(dot, ClaudeSettings()); err != nil {
		t.Skip("no symlinks")
	}
	if err := InstallHooks(); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Lstat(ClaudeSettings())
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the link was replaced by a file")
	}
	if ourCount(read(t, dot)) != 1 {
		t.Fatal("target not updated")
	}
	if tfi, _ := os.Stat(dot); runtime.GOOS != "windows" && tfi.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v", tfi.Mode().Perm())
	}
}

func TestRemoveHooksFollowsSymlink(t *testing.T) {
	home(t)
	dot := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(dot, []byte(`{}`), 0o644)
	os.MkdirAll(filepath.Dir(ClaudeSettings()), 0o755)
	if err := os.Symlink(dot, ClaudeSettings()); err != nil {
		t.Skip("no symlinks")
	}
	InstallHooks()
	if err := RemoveHooks(); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Lstat(ClaudeSettings())
	if fi.Mode()&os.ModeSymlink == 0 || ourCount(read(t, dot)) != 0 {
		t.Fatal("remove broke the link or left our entry")
	}
	// codex: same through a link
	os.MkdirAll(CodexDir(), 0o755)
	cdot := filepath.Join(t.TempDir(), "hooks.json")
	os.WriteFile(cdot, []byte(`{}`), 0o644)
	os.Symlink(cdot, CodexHooks())
	InstallHooks()
	if !strings.Contains(read(t, cdot), "codex-session-start") {
		t.Fatal("codex target not updated")
	}
	RemoveHooks()
	if strings.Contains(read(t, cdot), "codex-session-start") {
		t.Fatal("codex entry left")
	}
}

func TestHookConcurrentEditRemerges(t *testing.T) {
	home(t)
	p := writeSettings(t, `{"a": 1}`)
	// Simulate another tool writing between our read and rename: wrap merge once.
	calls := 0
	wrapped := func(content []byte, add bool) ([]byte, bool, error) {
		calls++
		if calls == 1 {
			os.WriteFile(p, []byte(`{"a": 1, "b": 2}`), 0o600)
		}
		return merge(content, "claude-session-start", runtime.GOOS, add)
	}
	manual := func() string { return manualLine("claude-session-start", runtime.GOOS) }
	if err := apply(p, true, wrapped, manual); err != nil {
		t.Fatal(err)
	}
	s := read(t, p)
	if !strings.Contains(s, `"b": 2`) || ourCount(s) != 1 || calls != 2 {
		t.Fatalf("calls %d:\n%s", calls, s)
	}
}

func TestHookKeepsIndentAndNoHTMLEscape(t *testing.T) {
	home(t)
	p := writeSettings(t, "{\n    \"model\": \"a<b\"\n}\n")
	InstallHooks()
	s := read(t, p)
	amp := "&&" // the hook command's own ampersands must survive unescaped
	if runtime.GOOS == "windows" {
		amp = "& " // PowerShell: if (Test-Path …) { & … }
	}
	if !strings.Contains(s, "\n    \"model\": \"a<b\"") || strings.Contains(s, `\u0026`) || strings.Contains(s, `\u003c`) || !strings.Contains(s, amp) {
		t.Fatal(s)
	}
	if _, err := os.Stat(p + ".bridget-bak"); err != nil {
		t.Fatal("backup")
	}
}

func TestHookEntryToleratesMissingBinary(t *testing.T) {
	h := t.TempDir()
	if runtime.GOOS == "windows" {
		_, cmd := Command("claude-session-start", "windows")
		c := exec.Command("powershell", "-NoProfile", "-Command", cmd)
		c.Env = append(os.Environ(), "USERPROFILE="+h)
		out, err := c.CombinedOutput()
		if err != nil || len(strings.TrimSpace(string(out))) != 0 {
			t.Fatalf("%v %q", err, out)
		}
		return
	}
	_, cmd := Command("claude-session-start", runtime.GOOS)
	c := exec.Command("sh", "-c", cmd)
	c.Env = append(os.Environ(), "HOME="+h)
	out, err := c.CombinedOutput()
	if err != nil || len(out) != 0 {
		t.Fatalf("%v %q", err, out)
	}
}

func TestCodexHookOnlyWhenCodexDirExists(t *testing.T) {
	h := home(t)
	InstallHooks()
	if _, err := os.Stat(CodexHooks()); err == nil {
		t.Fatal("codex hooks written without ~/.codex")
	}
	os.MkdirAll(filepath.Join(h, ".codex"), 0o755)
	InstallHooks()
	if !strings.Contains(read(t, CodexHooks()), "codex-session-start") {
		t.Fatal("codex hook missing")
	}
}

func TestRemoveHooksOnlyOurs(t *testing.T) {
	home(t)
	p := writeSettings(t, `{"hooks": {"SessionStart": [{"hooks": [{"type": "command", "command": "other"}]}]}}`)
	InstallHooks()
	RemoveHooks()
	s := read(t, p)
	if ourCount(s) != 0 || !strings.Contains(s, `"other"`) {
		t.Fatal(s)
	}
}

func TestAgentsBlockReplaceOnlyBetweenMarkers(t *testing.T) {
	home(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "AGENTS.md")
	os.WriteFile(p, []byte("# Mine\n\nkeep this\n\n<!-- bridget:start v0 -->\nold\n<!-- bridget:end -->\n\ntail text\n"), 0o644)
	if err := AgentsBlock(dir, "fid"); err != nil {
		t.Fatal(err)
	}
	s := read(t, p)
	if !strings.HasPrefix(s, "# Mine\n\nkeep this\n\n<!-- bridget:start v4 -->") || !strings.HasSuffix(s, "<!-- bridget:end -->\n\ntail text\n") || strings.Contains(s, "\nold\n") {
		t.Fatal(s)
	}
	if len(agentsBlock) > 1500 {
		t.Fatalf("AGENTS block %d chars", len(agentsBlock))
	}
}

func TestSkillUpgradeOnlyWhenNewer(t *testing.T) {
	h := home(t)
	p := filepath.Join(h, ".claude", "skills", "bridget", "SKILL.md")
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, []byte("name: bridget\n<!-- bridget-skill-version: 99 -->\nuser tweak"), 0o644)
	Skill()
	if !strings.Contains(read(t, p), "user tweak") {
		t.Fatal("newer skill overwritten")
	}
	os.WriteFile(p, []byte("name: bridget\n<!-- bridget-skill-version: 0 -->"), 0o644)
	Skill()
	if skillVersion(read(t, p)) != SkillVersion() {
		t.Fatal("older skill not upgraded")
	}
	for _, banned := range []string{" git ", "commit", "merge", "branch", " push", " pull", "blob"} {
		if strings.Contains(strings.ToLower(skillMD), banned) {
			t.Errorf("skill copy uses %q", banned)
		}
	}
}

func TestSkillAndAgentsBlock_PointSetupAtTheGuide(t *testing.T) {
	for name, text := range map[string]string{"SKILL.md": skillMD, "AGENTS block": agentsBlock} {
		for _, want := range []string{"`my_context` with `setup: true`", "`bridget_manual`", "`onboarding`"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s doesn't contain %s", name, want)
			}
		}
	}
}
