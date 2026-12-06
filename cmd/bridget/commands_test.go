package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/creds"
	"github.com/aiblewmymind/bridget-cli/internal/fakeserver"
	"github.com/aiblewmymind/bridget-cli/internal/install"
	"github.com/aiblewmymind/bridget-cli/internal/scan"
)

type cli struct {
	t    *testing.T
	srv  *fakeserver.Server
	home string
	root string
}

func newCLI(t *testing.T) *cli {
	home := t.TempDir()
	t.Setenv("BRIDGET_HOME", filepath.Join(home, ".amplifiers"))
	t.Setenv("BRIDGET_USER_HOME", home)
	s := fakeserver.New()
	t.Cleanup(s.Close)
	return &cli{t: t, srv: s, home: home, root: t.TempDir()}
}

func (c *cli) run(args ...string) (string, int) {
	c.t.Helper()
	root := newRoot()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(args)
	err := root.Execute()
	code := exitCode(err)
	var e *exitErr
	if errors.As(err, &e) && e.msg != "" {
		out.WriteString(e.msg)
	} else if err != nil && !errors.As(err, &e) {
		out.WriteString(err.Error())
	}
	return out.String(), code
}

func (c *cli) write(rel, content string) {
	p := filepath.Join(c.root, filepath.FromSlash(rel))
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, []byte(content), 0o644)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(p, old, old)
}

func (c *cli) link(extra ...string) (string, int) {
	return c.run(append([]string{"link", "good-code", c.root, "--server", c.srv.URL(), "--no-hook"}, extra...)...)
}

func TestLink_WritesCredentialAndFolderID(t *testing.T) {
	c := newCLI(t)
	c.srv.SetFile("brief.md", "hello", "ChatGPT")
	out, code := c.link()
	if code != 0 || !strings.Contains(out, "This folder is now your shared context. 1 file arrived") {
		t.Fatalf("%d %s", code, out)
	}
	if tok, err := creds.Load(c.srv.ExchangeHost); err != nil || tok != c.srv.Token {
		t.Fatalf("credential %q %v", tok, err)
	}
	id, err := os.ReadFile(filepath.Join(c.root, scan.FolderIDFile))
	if err != nil || len(strings.TrimSpace(string(id))) != 32 {
		t.Fatalf("folder id %q", id)
	}
	if b, _ := os.ReadFile(filepath.Join(c.root, "brief.md")); string(b) != "hello" {
		t.Fatal("first sync")
	}
	if b, _ := os.ReadFile(filepath.Join(c.root, "AGENTS.md")); !strings.Contains(string(b), "<!-- bridget:start v4 -->") {
		t.Fatal("AGENTS.md block")
	}
	if _, err := os.Stat(filepath.Join(c.home, ".claude", "skills", "bridget", "SKILL.md")); err != nil {
		t.Fatal("skill")
	}
}

func TestLink_RefusesSecondFolder(t *testing.T) {
	c := newCLI(t)
	c.link()
	other := t.TempDir()
	out, code := c.run("link", "good-code", other, "--server", c.srv.URL(), "--no-hook")
	if code == 0 || !strings.Contains(out, "This computer already shares") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestLink_BadCodeLeavesNothing(t *testing.T) {
	c := newCLI(t)
	out, code := c.run("link", "bad-code", c.root, "--server", c.srv.URL(), "--no-hook")
	if code == 0 {
		t.Fatal(out)
	}
	if _, err := config.Load(); !errors.Is(err, config.ErrNotLinked) {
		t.Fatal("config written")
	}
	if _, err := os.Stat(filepath.Join(c.root, scan.FolderIDFile)); err == nil {
		t.Fatal("id file written")
	}
	if _, err := creds.Load(c.srv.ExchangeHost); err == nil {
		t.Fatal("credential written")
	}
}

func folderHash(t *testing.T, root string) string {
	h := sha256.New()
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		fmt.Fprintln(h, p)
		if !d.IsDir() {
			b, _ := os.ReadFile(p)
			h.Write(b)
		}
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))
}

func TestUnlink_FolderByteIdentical(t *testing.T) {
	c := newCLI(t)
	c.write(".claude/settings.local.json", `{"x":1}`)
	c.write("notes.md", "n")
	c.link()
	c.run("sync", "--accept-local")
	before := folderHash(t, c.root)
	out, code := c.run("unlink")
	if code != 0 || !strings.Contains(out, "This folder is no longer shared. Its files are untouched") {
		t.Fatalf("%d %s", code, out)
	}
	if folderHash(t, c.root) != before {
		t.Fatal("unlink changed the folder")
	}
	if _, code := c.run("sync"); code != 8 {
		t.Fatalf("after unlink, sync exits 8, got %d", code)
	}
}

func TestUnlink_RemovesUserHooksOnly(t *testing.T) {
	c := newCLI(t)
	os.MkdirAll(filepath.Join(c.home, ".codex"), 0o755)
	settings := filepath.Join(c.home, ".claude", "settings.json")
	os.MkdirAll(filepath.Dir(settings), 0o755)
	os.WriteFile(settings, []byte(`{"model": "x", "hooks": {"SessionStart": [{"hooks": [{"type": "command", "command": "other-tool start"}]}]}}`), 0o644)
	otherSkill := filepath.Join(c.home, ".claude", "skills", "other", "SKILL.md")
	os.MkdirAll(filepath.Dir(otherSkill), 0o755)
	os.WriteFile(otherSkill, []byte("other"), 0o644)
	c.run("link", "good-code", c.root, "--server", c.srv.URL(), "--yes-hook")
	b, _ := os.ReadFile(settings)
	if !strings.Contains(string(b), "hook claude-session-start") {
		t.Fatalf("hook not installed: %s", b)
	}
	if b, _ := os.ReadFile(install.CodexHooks()); !strings.Contains(string(b), "codex-session-start") {
		t.Fatal("codex hook")
	}
	c.run("unlink")
	b, _ = os.ReadFile(settings)
	if strings.Contains(string(b), "session-start") || !strings.Contains(string(b), "other-tool start") || !strings.Contains(string(b), `"model"`) {
		t.Fatalf("after unlink: %s", b)
	}
	if _, err := os.Stat(filepath.Join(c.home, ".claude", "skills", "bridget")); err == nil {
		t.Fatal("our skill must go")
	}
	if _, err := os.Stat(otherSkill); err != nil {
		t.Fatal("other skills stay")
	}
}

func TestRestoreLocal_ListAndPick(t *testing.T) {
	c := newCLI(t)
	c.write("a.md", "first")
	c.link()
	c.run("sync", "--accept-local")
	c.srv.SetFile("a.md", "server rewrite", "ChatGPT")
	c.run("sync")
	out, _ := c.run("restore", "--local")
	if !strings.Contains(out, "1  ") || !strings.Contains(out, "a.md") {
		t.Fatal(out)
	}
	out, code := c.run("restore", "--local", "--pick", "1", "--no-sync")
	if code != 0 {
		t.Fatal(out)
	}
	if b, _ := os.ReadFile(filepath.Join(c.root, "a.md")); string(b) != "first" {
		t.Fatalf("restored %q", b)
	}
}

func TestRestoreLocal_CurrentFileGoesToTrashFirst(t *testing.T) {
	c := newCLI(t)
	c.write("a.md", "first")
	c.link()
	c.run("sync", "--accept-local")
	c.srv.SetFile("a.md", "second", "ChatGPT")
	c.run("sync")
	c.run("restore", "--local", "--pick", "1", "--no-sync")
	out, _ := c.run("restore", "--local", "a.md")
	if !strings.Contains(out, "2  ") {
		t.Fatalf("the replaced current file must be in the trash too:\n%s", out)
	}
}

func TestClaim_Taken(t *testing.T) {
	c := newCLI(t)
	c.srv.SetFile("tasks/t.md", "task: research\nstatus: doing\n\nbody\n", "ChatGPT")
	c.link()
	out, code := c.run("claim", "tasks/t.md")
	if code != 2 || !strings.Contains(out, "ChatGPT is already doing this task.") {
		t.Fatalf("%d %s", code, out)
	}
	c.srv.SetFile("tasks/u.md", "task: write\nstatus: open\n\nbody\n", "ChatGPT")
	out, code = c.run("claim", "tasks/u.md", "--as", "Claude Code")
	if code != 0 || !strings.Contains(out, "You've claimed tasks/u.md.") {
		t.Fatalf("%d %s", code, out)
	}
	if b, _ := os.ReadFile(filepath.Join(c.root, "tasks/u.md")); !strings.Contains(string(b), "status: doing") {
		t.Fatalf("claimed version synced: %s", b)
	}
}

func TestRestore_ListAndRestore(t *testing.T) {
	c := newCLI(t)
	c.write("a.md", "v1\n")
	c.link()
	c.run("sync", "--accept-local", "--as", "Claude Code")
	c.write("a.md", "v2\n")
	c.run("sync", "--as", "Claude Code")
	out, _ := c.run("restore", "a.md")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], "Claude Code") {
		t.Fatalf("history:\n%s", out)
	}
	ver := lines[1][strings.LastIndex(lines[1], " ")+1:]
	out, code := c.run("restore", "a.md", "--version", ver, "--as", "Claude Code")
	if code != 0 {
		t.Fatal(out)
	}
	if got, _ := c.srv.File("a.md"); got != "v1\n" {
		t.Fatalf("server %q\n%s", got, out)
	}
}

func TestUpdate_RefusesDowngrade(t *testing.T) {
	c := newCLI(t)
	c.link()
	cfg, _ := config.Load()
	rel := httptestRelease(t, `{"version":"0.0.0"}`)
	cfg.Releases, cfg.Env = rel+"/dev/", "dev"
	config.Save(cfg)
	out, code := c.run("update")
	if code != 0 || !strings.Contains(out, "You already have the latest Bridget.") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestSync_UpdateCheckNeverChangesExit(t *testing.T) {
	c := newCLI(t)
	c.link()
	cfg, _ := config.Load()
	cfg.Releases, cfg.Env = "http://127.0.0.1:1/dev/", "dev" // unreachable
	config.Save(cfg)
	if _, code := c.run("sync"); code != 0 {
		t.Fatalf("a failed update check changed sync's exit code: %d", code)
	}
}

func httptestRelease(t *testing.T, latest string) string {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/latest.json") {
			w.Write([]byte(latest))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts.URL
}

// Relinking the same folder without unlink first posts {unlinked: true} with
// the OLD credential, after a successful exchange and before the new credential is saved, so
// the server frees the old claim.
func TestLink_SameFolderRelinkReleasesOldClaimFirst(t *testing.T) {
	c := newCLI(t)
	if out, code := c.link("--no-agent"); code != 0 {
		t.Fatalf("link: %d %s", code, out)
	}
	c.srv.OldTokens = []string{c.srv.Token}
	c.srv.Token = "new-token"
	before := len(c.srv.Events())
	if out, code := c.link("--no-agent"); code != 0 {
		t.Fatalf("relink: %d %s", code, out)
	}
	got := c.srv.Events()[before:]
	if len(got) < 2 || got[0] != "exchange" || got[1] != "health unlinked test-token" {
		t.Fatalf("events %v, want the exchange, then the old credential's unlinked post", got)
	}
	if tok, _ := creds.Load(c.srv.ExchangeHost); tok != "new-token" {
		t.Fatalf("credential %q", tok)
	}
}

// Best effort: an old credential the server refuses doesn't stop the relink, and a first link
// (no config) posts nothing.
func TestLink_RelinkReleaseIsBestEffort(t *testing.T) {
	c := newCLI(t)
	if _, code := c.link("--no-agent"); code != 0 {
		t.Fatal("link")
	}
	if got := c.srv.Events(); len(got) != 1 || got[0] != "exchange" {
		t.Fatalf("first link events %v", got)
	}
	c.srv.Token = "new-token" // the old credential is now refused (401)
	if out, code := c.link("--no-agent"); code != 0 {
		t.Fatalf("relink: %d %s", code, out)
	}
	if got := c.srv.Events(); len(got) != 2 || got[1] != "exchange" {
		t.Fatalf("events %v", got)
	}
}
