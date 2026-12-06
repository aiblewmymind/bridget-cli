package main

import (
	"bytes"
	"encoding/json"
	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/install"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func (c *cli) hook(cwd, source string) (string, time.Duration) {
	c.t.Helper()
	in, _ := json.Marshal(map[string]string{"cwd": cwd, "source": source, "session_id": "s"})
	root := newRoot()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetIn(bytes.NewReader(in))
	root.SetArgs([]string{"hook", "claude-session-start"})
	start := time.Now()
	if err := root.Execute(); err != nil {
		c.t.Fatalf("hook returned an error: %v", err)
	}
	return out.String(), time.Since(start)
}

func linked(t *testing.T) *cli {
	c := newCLI(t)
	c.srv.BriefText = "THE BRIEF"
	if _, code := c.link(); code != 0 {
		t.Fatal("link")
	}
	return c
}

func TestHookCmd_SubfolderFindsRoot(t *testing.T) {
	c := linked(t)
	sub := filepath.Join(c.root, "clients", "acme")
	os.MkdirAll(sub, 0o755)
	out, _ := c.hook(sub, "startup")
	if !strings.HasPrefix(out, "Your shared context folder is up to date.\n") || !strings.Contains(out, "THE BRIEF") {
		t.Fatalf("%q", out)
	}
}

func TestHookCmd_NoopUnder50ms(t *testing.T) {
	c := linked(t)
	elsewhere := t.TempDir()
	before := c.srv.Calls["state"] + c.srv.Calls["brief"]
	out, d := c.hook(elsewhere, "startup")
	if out != "" || c.srv.Calls["state"]+c.srv.Calls["brief"] != before {
		t.Fatalf("%q", out)
	}
	if d > 50*time.Millisecond {
		t.Fatalf("no-op took %v", d)
	}
}

func TestHookCmd_OtherFolderIdIgnored(t *testing.T) {
	c := linked(t)
	copyDir := t.TempDir()
	os.WriteFile(filepath.Join(copyDir, ".amplifiers-folder-id"), []byte("someoneelsesfolderid0000000000x"), 0o644)
	if out, _ := c.hook(copyDir, "startup"); out != "" {
		t.Fatalf("%q", out)
	}
}

func TestHookCmd_CaseDifferentPathMatches(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("case-sensitive filesystem")
	}
	c := linked(t)
	os.MkdirAll(filepath.Join(c.root, "clients"), 0o755)
	alt := filepath.Join(filepath.Dir(c.root), strings.ToUpper(filepath.Base(c.root)), "CLIENTS")
	if _, err := os.Stat(alt); err != nil {
		t.Skip("filesystem is case-sensitive here")
	}
	if out, _ := c.hook(alt, "startup"); !strings.Contains(out, "THE BRIEF") {
		t.Fatalf("%q", out)
	}
}

func TestHookCmd_SymlinkedCwdMatches(t *testing.T) {
	c := linked(t)
	link := filepath.Join(t.TempDir(), "shortcut")
	if err := os.Symlink(c.root, link); err != nil {
		t.Skip("no symlinks")
	}
	if out, _ := c.hook(link, "startup"); !strings.Contains(out, "THE BRIEF") {
		t.Fatalf("%q", out)
	}
}

func TestHookCmd_NestedForeignIdKeepsWalking(t *testing.T) {
	c := linked(t)
	nested := filepath.Join(c.root, "vendor", "other")
	os.MkdirAll(nested, 0o755)
	os.WriteFile(filepath.Join(nested, ".amplifiers-folder-id"), []byte("foreignfolderidforeignfolderid00"), 0o644)
	if out, _ := c.hook(nested, "startup"); !strings.Contains(out, "THE BRIEF") {
		t.Fatalf("%q", out)
	}
}

func TestHookCmd_InsideProjectFocusesParent(t *testing.T) {
	c := linked(t)
	app := filepath.Join(c.root, "clients", "acme", "demo-app")
	os.MkdirAll(filepath.Join(app, ".git"), 0o755)
	os.MkdirAll(filepath.Join(app, "src"), 0o755)
	got := focusFor(mustCanon(t, c.root), filepath.Join(app, "src"))
	if got != "clients/acme" {
		t.Fatalf("focus %q", got)
	}
	if out, _ := c.hook(filepath.Join(app, "src"), "startup"); !strings.Contains(out, "THE BRIEF") {
		t.Fatalf("%q", out)
	}
}

func mustCanon(t *testing.T, p string) string {
	cfgRoot, _, ok := findLinked(p)
	if !ok {
		t.Fatal("not linked")
	}
	return cfgRoot.Folder
}

func TestHookCmd_UsesStdinCwdNotProcessDir(t *testing.T) {
	c := linked(t)
	wd, _ := os.Getwd()
	os.Chdir(c.root)
	defer os.Chdir(wd)
	if out, _ := c.hook(t.TempDir(), "startup"); out != "" {
		t.Fatalf("process dir used: %q", out)
	}
}

func TestHookCmd_BriefUnder10000(t *testing.T) {
	c := linked(t)
	c.srv.BriefText = strings.Repeat("brief line\n", 655) // ≈ 7,200 characters
	out, _ := c.hook(c.root, "startup")
	if len([]rune(out)) > 9500 || !strings.HasPrefix(out, "Your shared context folder is up to date.") {
		t.Fatalf("%d chars", len(out))
	}
}

func TestHookCmd_OutsideFolderPrintsNothing(t *testing.T) {
	c := newCLI(t) // not linked at all
	if out, _ := c.hook(c.root, "startup"); out != "" {
		t.Fatalf("%q", out)
	}
}

func TestHookCmd_ResumeNoBrief(t *testing.T) {
	c := linked(t)
	out, _ := c.hook(c.root, "resume")
	if strings.Contains(out, "THE BRIEF") || !strings.Contains(out, "up to date") {
		t.Fatalf("%q", out)
	}
}

func TestHookCmd_DeadlineThenBrief(t *testing.T) {
	c := linked(t)
	c.write("new.md", "x")
	c.run("sync", "--accept-local")
	c.write("new2.md", "y")
	old := hookDeadline
	hookDeadline = 1 * time.Second
	defer func() { hookDeadline = old }()
	c.srv.CommitDelay = 3 * time.Second
	out, d := c.hook(c.root, "startup")
	c.srv.CommitDelay = 0
	if !strings.Contains(out, "THE BRIEF") || d > 6*time.Second {
		t.Fatalf("%v %q", d, out)
	}
}

func TestHookCmd_TruncatesAt9500(t *testing.T) {
	c := linked(t)
	c.srv.BriefText = strings.Repeat("x", 120) + "\n" + strings.Repeat(strings.Repeat("y", 99)+"\n", 200)
	out, _ := c.hook(c.root, "startup")
	if n := len([]rune(out)); n > 9500 || !strings.HasSuffix(out, "\n") || !strings.HasPrefix(out, "Your shared context") {
		t.Fatalf("%d", n)
	}
}

// hookRaw runs `bridget hook <sub>` with the given stdin and returns stdout.
func (c *cli) hookRaw(sub string, stdin []byte) string {
	c.t.Helper()
	root := newRoot()
	var out, errb bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errb)
	root.SetIn(bytes.NewReader(stdin))
	root.SetArgs([]string{"hook", sub})
	if err := root.Execute(); err != nil {
		c.t.Fatalf("hook %s returned an error: %v", sub, err)
	}
	return out.String()
}

type injectSteps struct {
	InjectSteps []struct {
		SystemMessage struct {
			SystemMessage string `json:"systemMessage"`
		} `json:"systemMessage"`
	} `json:"injectSteps"`
}

// checkInjectSteps: stdout is exactly one JSON object whose first step carries the context.
func checkInjectSteps(t *testing.T, out string) string {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(out))
	dec.DisallowUnknownFields()
	var v injectSteps
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("stdout isn't the injectSteps JSON: %v\n%q", err, out)
	}
	if dec.More() || strings.TrimSpace(out[dec.InputOffset():]) != "" {
		t.Fatalf("extra output after the JSON: %q", out)
	}
	if len(v.InjectSteps) != 1 || v.InjectSteps[0].SystemMessage.SystemMessage == "" {
		t.Fatalf("%q", out)
	}
	return v.InjectSteps[0].SystemMessage.SystemMessage
}

func TestHookAntigravityPrintsInjectSteps(t *testing.T) {
	c := linked(t)
	in, _ := json.Marshal(map[string]string{"cwd": c.root})
	msg := checkInjectSteps(t, c.hookRaw("antigravity-session-start", in))
	if !strings.HasPrefix(msg, "Your shared context folder is up to date.\n") || !strings.Contains(msg, "THE BRIEF") {
		t.Fatalf("%q", msg)
	}
}

func TestHookAntigravityNoCwdUsesWorkingDir(t *testing.T) {
	c := linked(t)
	sub := filepath.Join(c.root, "clients")
	os.MkdirAll(sub, 0o755)
	t.Chdir(sub)
	msg := checkInjectSteps(t, c.hookRaw("antigravity-session-start", []byte(`{}`)))
	if !strings.Contains(msg, "THE BRIEF") {
		t.Fatalf("%q", msg)
	}
}

func TestHookAntigravityOutsideFolderPrintsEmptyObject(t *testing.T) {
	c := linked(t)
	t.Chdir(t.TempDir())
	before := c.srv.Calls["state"] + c.srv.Calls["brief"]
	if out := c.hookRaw("antigravity-session-start", []byte(`{}`)); strings.TrimSpace(out) != "{}" {
		t.Fatalf("%q", out)
	}
	if c.srv.Calls["state"]+c.srv.Calls["brief"] != before {
		t.Fatal("network call outside the linked folder")
	}
}

// Claude and Codex keep today's behaviour: no cwd on stdin means no output, whatever the
// process's working folder.
func TestHookClaudeNoCwdPrintsNothing(t *testing.T) {
	c := linked(t)
	t.Chdir(c.root)
	for _, sub := range []string{"claude-session-start", "codex-session-start"} {
		if out := c.hookRaw(sub, []byte(`{}`)); out != "" {
			t.Fatalf("%s: %q", sub, out)
		}
	}
}

func (c *cli) hookArgs(stdin []byte, args ...string) string {
	c.t.Helper()
	root := newRoot()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&bytes.Buffer{})
	root.SetIn(bytes.NewReader(stdin))
	root.SetArgs(append([]string{"hook"}, args...))
	if err := root.Execute(); err != nil {
		c.t.Fatalf("hook %v returned an error: %v", args, err)
	}
	return out.String()
}

func TestHookSessionStartUsesAsLabel(t *testing.T) {
	c := linked(t)
	in, _ := json.Marshal(map[string]string{"cwd": c.root})
	want := c.hookRaw("claude-session-start", in)
	c.write("note.md", "from cursor\n")
	got := c.hookArgs(in, "session-start", "--as", "Cursor")
	if got != want {
		t.Fatalf("output differs from the Claude hook's:\n%q\n%q", got, want)
	}
	if a := c.srv.Author("note.md"); a != "Cursor" {
		t.Fatalf("sync label %q, want Cursor", a)
	}
	c.write("other.md", "no flag\n")
	c.hookArgs(in, "session-start")
	if a := c.srv.Author("other.md"); a != "AI" {
		t.Fatalf("default label %q, want AI", a)
	}
}

func TestHookCommandPrintsTolerantCommand(t *testing.T) {
	out := newRoot()
	var b bytes.Buffer
	out.SetOut(&b)
	out.SetArgs([]string{"hook", "command", "--as", "Cursor"})
	if err := out.Execute(); err != nil {
		t.Fatal(err)
	}
	got := b.String()
	if strings.Count(got, "\n") != 1 || !strings.Contains(got, `hook session-start --as "Cursor"`) {
		t.Fatalf("%q", got)
	}
	if runtime.GOOS != "windows" {
		for _, w := range []string{`[ -x "$HOME/.amplifiers/bin/bridget" ]`, "|| true"} {
			if !strings.Contains(got, w) {
				t.Fatalf("missing %q in %q", w, got)
			}
		}
	}
	_, win, err := install.CommandAs("session-start", "windows", "Cursor")
	if err != nil || !strings.Contains(win, "Test-Path") || !strings.Contains(win, `hook session-start --as "Cursor" }`) {
		t.Fatalf("%q %v", win, err)
	}
}

func TestHookCommandRejectsUnsafeName(t *testing.T) {
	for _, n := range []string{`a"b`, "a$b", "a`b", `a\b`, "a\nb", ""} {
		if _, _, err := install.CommandAs("session-start", "linux", n); err == nil {
			t.Fatalf("%q accepted", n)
		}
	}
}

func TestHookQuestionNamesAnyFolderAI(t *testing.T) {
	if !strings.Contains(hookQuestion, "Start every session of your AIs that work in this folder, and its sub-folders, with your context loaded?") || strings.Contains(hookQuestion, "Claude Code session") {
		t.Fatal(hookQuestion)
	}
}

func TestHookSessionStartEmptyAsFallsBackToAI(t *testing.T) {
	c := linked(t)
	in, _ := json.Marshal(map[string]string{"cwd": c.root})
	c.write("empty.md", "x\n")
	c.hookArgs(in, "session-start", "--as", "")
	if a := c.srv.Author("empty.md"); a != "AI" {
		t.Fatalf("label %q, want AI", a)
	}
}

// One hook file left untouched: the success line names only what was added, and the manual
// edit is still printed.
func TestLinkHookOnly_PartialInstallSaysBoth(t *testing.T) {
	c := linked(t)
	os.MkdirAll(filepath.Join(c.home, ".codex"), 0o755)
	os.WriteFile(filepath.Join(c.home, ".codex", "hooks.json"), []byte("[not json"), 0o644)
	out, code := c.run("link", "--hook-only", "--yes-hook")
	if code != 0 {
		t.Fatalf("%d %q", code, out)
	}
	if !strings.Contains(out, "New sessions of Claude Code in this folder and its sub-folders now start with your context loaded.") {
		t.Fatalf("no success line for Claude Code: %q", out)
	}
	if !strings.Contains(out, "hooks.json wasn't changed") {
		t.Fatalf("no manual-edit message: %q", out)
	}
}

// The hook says its brief replaces the start line's my_context call, and adds the
// no-sync-before-reading line only when the background app is on.
func TestHookCmd_SaysBriefReplacesMyContext(t *testing.T) {
	c := linked(t)
	out, _ := c.hook(c.root, "startup")
	if !strings.Contains(out, contextLine+"\n\nTHE BRIEF") || strings.Contains(out, agentSyncLine) {
		t.Fatalf("%q", out)
	}
	if strings.Index(out, "up to date") > strings.Index(out, contextLine) {
		t.Fatalf("status line must come first: %q", out)
	}
}

func TestHookCmd_AgentOnSaysNoSyncBeforeReading(t *testing.T) {
	c := linked(t)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Agent = config.AgentOn
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	out, _ := c.hook(c.root, "startup")
	if !strings.Contains(out, contextLine+"\n"+agentSyncLine+"\n\nTHE BRIEF") {
		t.Fatalf("%q", out)
	}
}

func TestHookCmd_ResumeOmitsSessionLines(t *testing.T) {
	c := linked(t)
	out, _ := c.hook(c.root, "resume")
	if strings.Contains(out, contextLine) {
		t.Fatalf("%q", out)
	}
}

func TestBriefCmd_PrintsSessionLines(t *testing.T) {
	c := linked(t)
	out, code := c.run("brief")
	if code != 0 || !strings.Contains(out, contextLine+"\nTHE BRIEF") {
		t.Fatalf("%d %q", code, out)
	}
}
