package install

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// supersetStatus is the real ~/.gemini/config/hooks.json another tool wrote (spike results,
// 2026-12-04): named groups, each mapping events to a flat array of handlers.
const supersetStatus = `{
  "superset-status": {
    "PreInvocation": [
      {
        "type": "command",
        "command": "[ -n \"$SUPERSET_HOME_DIR\" ] && [ -x \"$SUPERSET_HOME_DIR/hooks/notify.sh\" ] && SUPERSET_HOOK_HARNESS=agy SUPERSET_HOOK_EVENT=Start \"$SUPERSET_HOME_DIR/hooks/notify.sh\" || true",
        "timeout": 10
      }
    ],
    "Stop": [
      {
        "type": "command",
        "command": "[ -n \"$SUPERSET_HOME_DIR\" ] && [ -x \"$SUPERSET_HOME_DIR/hooks/notify.sh\" ] && SUPERSET_HOOK_HARNESS=agy SUPERSET_HOOK_EVENT=Stop \"$SUPERSET_HOME_DIR/hooks/notify.sh\" || true",
        "timeout": 10
      }
    ]
  }
}
`

// hookOS drives installHooks as a non-Windows system: on Windows the Antigravity hook is
// skipped by design (TestAntigravityNoHookOnWindowsButSkill), so tests of the hook file pin
// the OS instead of using runtime.GOOS.
const hookOS = "linux"

// antigravityHome makes a temp HOME with ~/.gemini/config present.
func antigravityHome(t *testing.T) string {
	h := home(t)
	if err := os.MkdirAll(filepath.Join(h, ".gemini", "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	return h
}

func writeAntigravity(t *testing.T, content string) string {
	p := AntigravityHooks()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

type agHandler struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout *int   `json:"timeout"`
}

func decodeGroups(t *testing.T, s string) map[string]map[string][]agHandler {
	t.Helper()
	var m map[string]map[string][]agHandler
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("%v\n%s", err, s)
	}
	return m
}

func checkOurGroup(t *testing.T, g map[string][]agHandler) {
	t.Helper()
	ss := g["SessionStart"]
	if len(g) != 1 || len(ss) != 1 {
		t.Fatalf("bridget group: %+v", g)
	}
	h := ss[0]
	if h.Type != "command" || h.Timeout == nil || *h.Timeout != 20 || !strings.Contains(h.Command, "hook antigravity-session-start") {
		t.Fatalf("handler: %+v", h)
	}
}

func TestAntigravityPaths(t *testing.T) {
	h := home(t)
	if AntigravityDir() != filepath.Join(h, ".gemini", "config") || AntigravityHooks() != filepath.Join(h, ".gemini", "config", "hooks.json") {
		t.Fatal(AntigravityDir(), AntigravityHooks())
	}
	if HaveAntigravity() {
		t.Fatal("no ~/.gemini/config yet")
	}
	os.MkdirAll(filepath.Join(h, ".gemini"), 0o755)
	os.WriteFile(filepath.Join(h, ".gemini", "config"), []byte("a file"), 0o644)
	if HaveAntigravity() {
		t.Fatal("a file is not the folder")
	}
	os.Remove(filepath.Join(h, ".gemini", "config"))
	os.MkdirAll(AntigravityDir(), 0o755)
	if !HaveAntigravity() {
		t.Fatal("folder present")
	}
}

func TestAntigravityAddKeepsOtherGroups(t *testing.T) {
	for _, goos := range []string{"darwin", "windows"} {
		next, changed, err := mergeAntigravity([]byte(supersetStatus), goos, true)
		if err != nil || !changed {
			t.Fatalf("%s: %v %v", goos, changed, err)
		}
		s := string(next)
		if !strings.HasPrefix(s, strings.TrimSuffix(supersetStatus, "\n}\n")) {
			t.Fatalf("%s: superset-status changed:\n%s", goos, s)
		}
		g := decodeGroups(t, s)
		if len(g["superset-status"]["PreInvocation"]) != 1 || len(g["superset-status"]["Stop"]) != 1 {
			t.Fatalf("%s: other group damaged:\n%s", goos, s)
		}
		checkOurGroup(t, g["bridget"])
		if strings.Contains(s, "\\u0026") {
			t.Fatalf("%s: HTML-escaped:\n%s", goos, s)
		}
		_, want := Command("antigravity-session-start", goos)
		if g["bridget"]["SessionStart"][0].Command != want {
			t.Fatalf("%s: command %q", goos, g["bridget"]["SessionStart"][0].Command)
		}
	}
}

func TestAntigravityAddIsIdempotent(t *testing.T) {
	once, _, err := mergeAntigravity([]byte(supersetStatus), "darwin", true)
	if err != nil {
		t.Fatal(err)
	}
	twice, _, err := mergeAntigravity(once, "darwin", true)
	if err != nil || string(twice) != string(once) {
		t.Fatalf("%v\n%s\n---\n%s", err, once, twice)
	}
	// through the file path too: one group, one handler
	antigravityHome(t)
	p := writeAntigravity(t, supersetStatus)
	installHooks(hookOS)
	first := read(t, p)
	installHooks(hookOS)
	if read(t, p) != first || strings.Count(first, "antigravity-session-start") != 1 {
		t.Fatal(read(t, p))
	}
}

func TestAntigravityRemoveDropsOnlyOurs(t *testing.T) {
	added, _, _ := mergeAntigravity([]byte(supersetStatus), "darwin", true)
	removed, changed, err := mergeAntigravity(added, "darwin", false)
	if err != nil || !changed || string(removed) != supersetStatus {
		t.Fatalf("%v %v\n%s", changed, err, removed)
	}
	// nothing of ours: unchanged
	same, changed, err := mergeAntigravity([]byte(supersetStatus), "darwin", false)
	if err != nil || changed || string(same) != supersetStatus {
		t.Fatalf("%v %v", changed, err)
	}
	// through RemoveHooks
	antigravityHome(t)
	p := writeAntigravity(t, supersetStatus)
	installHooks(hookOS)
	if err := RemoveHooks(); err != nil {
		t.Fatal(err)
	}
	if read(t, p) != supersetStatus {
		t.Fatal(read(t, p))
	}
}

// RemoveHooks decides by hooks.json itself: a missing file is never created, and an existing
// one is cleaned even when ~/.gemini/config is a link to a dotfiles folder.
func TestAntigravityRemoveDecidesByFile(t *testing.T) {
	antigravityHome(t)
	RemoveHooks()
	if _, err := os.Stat(AntigravityHooks()); err == nil {
		t.Fatal("remove created hooks.json")
	}
	h := home(t) // ~/.gemini/config will be a link
	dot := filepath.Join(t.TempDir(), "hooks.json")
	added, _, _ := mergeAntigravity([]byte(supersetStatus), runtime.GOOS, true)
	os.WriteFile(dot, added, 0o644)
	os.MkdirAll(filepath.Join(h, ".gemini"), 0o755)
	if err := os.Symlink(filepath.Dir(dot), filepath.Join(h, ".gemini", "config")); err != nil {
		t.Skip("no symlinks")
	}
	if err := RemoveHooks(); err != nil {
		t.Fatal(err)
	}
	if read(t, dot) != supersetStatus {
		t.Fatal(read(t, dot))
	}
}

func TestAntigravityBadShapeUntouched(t *testing.T) {
	for _, body := range []string{`[]`, `{"x":1}`, `{"x":{"SessionStart":{}}}`, `{"x":{"SessionStart":[1]}}`, `{"bridget": 1}`, `{"model": "opus",`} {
		if _, _, err := mergeAntigravity([]byte(body), "darwin", true); !errors.Is(err, ErrUnparseable) {
			t.Errorf("%s: merge err %v", body, err)
		}
		antigravityHome(t)
		p := writeAntigravity(t, body)
		err := installHooks(hookOS)
		var me *ManualEdit
		if !asManual(err, &me) || !errors.Is(err, ErrUnparseable) {
			t.Errorf("%s: want ManualEdit, got %v", body, err)
			continue
		}
		if read(t, p) != body {
			t.Errorf("%s: touched", body)
		}
		if me.File != p {
			t.Errorf("%s: file %q", body, me.File)
		}
		var snippet map[string]map[string][]agHandler
		if err := json.Unmarshal([]byte("{"+me.Line+"}"), &snippet); err != nil {
			t.Errorf("%s: line %q doesn't parse as the flat snippet: %v", body, me.Line, err)
			continue
		}
		if len(snippet) != 1 || strings.Contains(me.Line, `"hooks"`) {
			t.Errorf("%s: line %q", body, me.Line)
		}
		checkOurGroup(t, snippet["bridget"])
		if err := RemoveHooks(); !asManual(err, &me) {
			t.Errorf("%s: remove on a bad shape: %v", body, err)
		}
		if read(t, p) != body {
			t.Errorf("%s: touched by remove", body)
		}
	}
}

func TestAntigravityFollowsSymlink(t *testing.T) {
	antigravityHome(t)
	dot := filepath.Join(t.TempDir(), "dotfiles", "hooks.json")
	os.MkdirAll(filepath.Dir(dot), 0o755)
	os.WriteFile(dot, []byte(supersetStatus), 0o640)
	if err := os.Symlink(dot, AntigravityHooks()); err != nil {
		t.Skip("no symlinks")
	}
	if err := installHooks(hookOS); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Lstat(AntigravityHooks())
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the link was replaced by a file")
	}
	checkOurGroup(t, decodeGroups(t, read(t, dot))["bridget"])
	if tfi, _ := os.Stat(dot); runtime.GOOS != "windows" && tfi.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v", tfi.Mode().Perm())
	}
	if err := RemoveHooks(); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Lstat(AntigravityHooks()); fi.Mode()&os.ModeSymlink == 0 || read(t, dot) != supersetStatus {
		t.Fatal("remove broke the link or left our group")
	}
}

func TestAntigravityWritesBackup(t *testing.T) {
	antigravityHome(t)
	p := writeAntigravity(t, supersetStatus)
	if err := installHooks(hookOS); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(p + ".bridget-bak"); err != nil || string(b) != supersetStatus {
		t.Fatalf("backup: %v %q", err, b)
	}
}

func TestAntigravityEmptyFileCreates(t *testing.T) {
	for _, existing := range []*string{nil, ptr(""), ptr("  \n")} {
		antigravityHome(t)
		if existing != nil {
			writeAntigravity(t, *existing)
		}
		if err := installHooks(hookOS); err != nil {
			t.Fatal(err)
		}
		g := decodeGroups(t, read(t, AntigravityHooks()))
		if len(g) != 1 {
			t.Fatalf("%v", g)
		}
		checkOurGroup(t, g["bridget"])
	}
	// without ~/.gemini/config nothing is written
	home(t)
	installHooks(hookOS)
	if _, err := os.Stat(AntigravityHooks()); err == nil {
		t.Fatal("hooks.json written without ~/.gemini/config")
	}
}

func ptr(s string) *string { return &s }

func TestSkillDirsIncludesAntigravity(t *testing.T) {
	h := home(t)
	want := filepath.Join(h, ".gemini", "config", "skills", "bridget")
	for _, d := range SkillDirs() {
		if d == want {
			t.Fatal("antigravity skill dir without ~/.gemini/config")
		}
	}
	os.MkdirAll(filepath.Join(h, ".gemini", "config"), 0o755)
	found := false
	for _, d := range SkillDirs() {
		found = found || d == want
	}
	if !found {
		t.Fatalf("%v", SkillDirs())
	}
	if err := Skill(); err != nil {
		t.Fatal(err)
	}
	if skillVersion(read(t, filepath.Join(want, "SKILL.md"))) != SkillVersion() {
		t.Fatal("skill not written")
	}
	if err := RemoveSkills(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(want); err == nil {
		t.Fatal("RemoveSkills left the antigravity skill")
	}
}

func TestRefreshDoesNotRecreateRemovedAntigravitySkill(t *testing.T) {
	h := antigravityHome(t)
	p := filepath.Join(h, ".gemini", "config", "skills", "bridget", "SKILL.md")
	if err := Refresh("", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err == nil {
		t.Fatal("Refresh recreated a removed skill")
	}
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, []byte("name: bridget\n<!-- bridget-skill-version: 1 -->"), 0o644)
	if err := Refresh("", "", nil); err != nil {
		t.Fatal(err)
	}
	if skillVersion(read(t, p)) != SkillVersion() {
		t.Fatal("old antigravity skill not refreshed")
	}
}

func TestAntigravityManualHintSaysTopLevel(t *testing.T) {
	antigravityHome(t)
	writeAntigravity(t, `[]`)
	err := installHooks(hookOS)
	var me *ManualEdit
	if !asManual(err, &me) || me.Hint != antigravityManualHint || !strings.Contains(err.Error(), "by hand at the top level of hooks.json, next to any existing groups: ") {
		t.Fatalf("%v", err)
	}
	// Claude's message has no hint
	home(t)
	writeSettings(t, `{"hooks": []}`)
	err = installHooks(hookOS)
	if !asManual(err, &me) || me.Hint != "" || !strings.Contains(err.Error(), "by hand: ") {
		t.Fatalf("%v", err)
	}
}

func TestAntigravityNoHookOnWindowsButSkill(t *testing.T) {
	h := antigravityHome(t)
	p := writeAntigravity(t, supersetStatus)
	if err := installHooks("windows"); err != nil {
		t.Fatal(err)
	}
	if read(t, p) != supersetStatus {
		t.Fatal("hooks.json changed on windows")
	}
	if _, err := os.Stat(p + ".bridget-bak"); err == nil {
		t.Fatal("backup written on windows")
	}
	if err := Skill(); err != nil {
		t.Fatal(err)
	}
	if skillVersion(read(t, filepath.Join(h, ".gemini", "config", "skills", "bridget", "SKILL.md"))) != SkillVersion() {
		t.Fatal("antigravity skill not written")
	}
	// remove still cleans our group whatever the OS
	added, _, _ := mergeAntigravity([]byte(supersetStatus), "windows", true)
	os.WriteFile(p, added, 0o644)
	if err := RemoveHooks(); err != nil || read(t, p) != supersetStatus {
		t.Fatalf("%v\n%s", err, read(t, p))
	}
}

// The names reported as added are only the AIs whose hook is now in place.
func TestInstallHooksAddedNamesOnlyWhatWasAdded(t *testing.T) {
	antigravityHome(t)
	writeAntigravity(t, supersetStatus)
	added, err := installHooksAdded("windows")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(added, ",") != "Claude Code" {
		t.Fatalf("windows: %v", added)
	}
	added, err = installHooksAdded("linux")
	if err != nil || strings.Join(added, ",") != "Claude Code,Antigravity" {
		t.Fatalf("linux: %v %v", added, err)
	}
}

// AntigravitySkill writes the skill when absent and leaves a foreign SKILL.md alone.
func TestAntigravitySkill(t *testing.T) {
	h := antigravityHome(t)
	p := filepath.Join(h, ".gemini", "config", "skills", "bridget", "SKILL.md")
	if err := AntigravitySkill(); err != nil || skillVersion(read(t, p)) != SkillVersion() {
		t.Fatalf("not written: %v", err)
	}
	os.WriteFile(p, []byte("someone else's"), 0o644)
	if err := AntigravitySkill(); err != nil || read(t, p) != "someone else's" {
		t.Fatalf("foreign skill overwritten: %v", err)
	}
}

func TestSkillIntoRefusesForeignFolder(t *testing.T) {
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, "bridget"), 0o755)
	os.WriteFile(filepath.Join(d, "bridget", "x.md"), []byte("x"), 0o644)
	if err := SkillInto(d); !errors.Is(err, ErrForeignSkillFolder) {
		t.Fatalf("got %v", err)
	}
}

// RemoveSkills deletes our SKILL.md and the folder only if it is then empty.
func TestRemoveSkillsKeepsOtherFiles(t *testing.T) {
	d := t.TempDir()
	if err := SkillInto(d); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(d, "bridget", "mine.txt")
	os.WriteFile(other, []byte("mine"), 0o644)
	if err := RemoveSkills([]string{d}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d, "bridget", "SKILL.md")); err == nil {
		t.Fatal("SKILL.md left")
	}
	if read(t, other) != "mine" {
		t.Fatal("user file lost")
	}
	os.Remove(other)
	SkillInto(d)
	RemoveSkills([]string{d})
	if _, err := os.Stat(filepath.Join(d, "bridget")); err == nil {
		t.Fatal("empty folder left")
	}
}
