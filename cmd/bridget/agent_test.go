package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/creds"
	"github.com/aiblewmymind/bridget-cli/internal/release"
	"github.com/aiblewmymind/bridget-cli/internal/service"
	"github.com/aiblewmymind/bridget-cli/internal/version"
)

// fakeSvc stands in for the OS registration in every test of this package.
type fakeSvc struct {
	mu          sync.Mutex
	installs    []string
	uninstalls  int
	installed   bool
	running     bool
	unsupported string
	installErr  error
	onUninstall func()
	restarts    int
	restartErr  error
	statusErr   error
	notRunning  bool // Install registers but the app doesn't start
}

func (f *fakeSvc) Restart() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restarts++
	return f.restartErr
}

func (f *fakeSvc) Install(exe string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.installErr != nil {
		return f.installErr
	}
	f.installs = append(f.installs, exe)
	f.installed, f.running = true, !f.notRunning
	return nil
}

func (f *fakeSvc) Uninstall() error {
	f.mu.Lock()
	hook := f.onUninstall
	f.uninstalls++
	f.installed, f.running = false, false
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

func (f *fakeSvc) Status() (bool, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.installed, f.running, f.statusErr
}

func (f *fakeSvc) Supported() (bool, string) {
	if f.unsupported != "" {
		return false, f.unsupported
	}
	return true, ""
}

// TestMain makes sure no test in this package ever reaches launchctl, schtasks or systemctl:
// the OS registration is a fake, and the OS tool runner fails loudly if anything bypasses it.
func TestMain(m *testing.M) {
	service.Default = &fakeSvc{}
	service.Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		panic(fmt.Sprintf("test ran an OS tool: %s %v", name, args))
	}
	isTerminal = func(io.Reader) bool { return false }
	// No test reaches a real release server: the release client only talks to loopback.
	newReleaseClient = func() *release.Client {
		return &release.Client{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, HTTP: &http.Client{Transport: loopbackOnly{}}}
	}
	os.Exit(m.Run())
}

type loopbackOnly struct{}

func (loopbackOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if h := r.URL.Hostname(); h != "127.0.0.1" && h != "localhost" && h != "::1" {
		panic("test contacted a release server: " + r.URL.String())
	}
	return http.DefaultTransport.RoundTrip(r)
}

func useFakeSvc(t *testing.T) *fakeSvc {
	t.Helper()
	f := &fakeSvc{}
	old := service.Default
	service.Default = f
	t.Cleanup(func() { service.Default = old })
	return f
}

func atTerminal(t *testing.T) {
	t.Helper()
	old := isTerminal
	isTerminal = func(io.Reader) bool { return true }
	t.Cleanup(func() { isTerminal = old })
}

func (c *cli) runIn(stdin string, args ...string) (string, int) {
	c.t.Helper()
	root := newRoot()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(args)
	err := root.Execute()
	var e *exitErr
	if errors.As(err, &e) && e.msg != "" {
		out.WriteString(e.msg)
	}
	return out.String(), exitCode(err)
}

func folderID(t *testing.T) string {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	return cfg.FolderID
}

func agentChoice(t *testing.T) string {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Agent
}

func countPosts(hs []api.HealthBody) (unlinked, off, conds int) {
	for _, h := range hs {
		switch {
		case h.Unlinked:
			unlinked++
		case h.AgentOff:
			off++
		default:
			conds++
		}
	}
	return
}

func TestLink_AgentInstallsAfterFirstPass(t *testing.T) {
	c := newCLI(t)
	f := useFakeSvc(t)
	c.srv.SetFile("brief.md", "hello", "ChatGPT")
	out, code := c.link("--agent")
	if code != 0 || len(f.installs) != 1 || f.installs[0] == "" {
		t.Fatalf("%d %v %s", code, f.installs, out)
	}
	if b, _ := os.ReadFile(c.root + "/brief.md"); string(b) != "hello" {
		t.Fatal("first pass")
	}
	if agentChoice(t) != config.AgentOn || !strings.Contains(out, "background app is on") || !strings.Contains(out, "bridget agent uninstall") {
		t.Fatalf("%q %s", agentChoice(t), out)
	}
	if strings.Contains(out, "Ask the user: Bridget can also run") {
		t.Fatal("no question after a yes")
	}
	if _, off, _ := countPosts(c.srv.HealthPosts(folderID(t))); off != 0 {
		t.Fatal("a yes posts no agent_off")
	}
}

func TestLink_NoAgentPostsAgentOff(t *testing.T) {
	c := newCLI(t)
	f := useFakeSvc(t)
	out, code := c.link("--no-agent")
	if code != 0 || len(f.installs) != 0 {
		t.Fatalf("%d %v %s", code, f.installs, out)
	}
	hs := c.srv.HealthPosts(folderID(t))
	if len(hs) != 1 || !hs[0].AgentOff {
		t.Fatalf("posts %+v", hs)
	}
	if agentChoice(t) != config.AgentOff || strings.Contains(out, "Ask the user: Bridget can also run") {
		t.Fatalf("%q %s", agentChoice(t), out)
	}
	if h, ok := service.LoadLastHealth(); !ok || h.Status != "agent_off" || !h.Sent {
		t.Fatalf("last health %+v", h)
	}
}

func TestLink_NoAnswerNoTerminalPrintsQuestion(t *testing.T) {
	c := newCLI(t)
	f := useFakeSvc(t)
	out, code := c.link()
	if code != 0 || len(f.installs) != 0 || !strings.Contains(out, agentQuestion()) {
		t.Fatalf("%d %v %s", code, f.installs, out)
	}
	if len(c.srv.HealthPosts(folderID(t))) != 0 || agentChoice(t) != "" {
		t.Fatal("no answer records nothing")
	}
}

func TestLink_InteractiveDefaultsToNo(t *testing.T) {
	c := newCLI(t)
	f := useFakeSvc(t)
	atTerminal(t)
	out, code := c.runIn("\n", "link", "good-code", c.root, "--server", c.srv.URL(), "--no-hook")
	if code != 0 || len(f.installs) != 0 || !strings.Contains(out, "[y/N]") {
		t.Fatalf("%d %v %s", code, f.installs, out)
	}
	hs := c.srv.HealthPosts(folderID(t))
	if len(hs) != 1 || !hs[0].AgentOff || agentChoice(t) != config.AgentOff {
		t.Fatalf("N records agent_off like --no-agent: %+v %q", hs, agentChoice(t))
	}
}

func TestLink_InteractiveYesInstalls(t *testing.T) {
	c := newCLI(t)
	f := useFakeSvc(t)
	atTerminal(t)
	out, code := c.runIn("Y\n", "link", "good-code", c.root, "--server", c.srv.URL(), "--no-hook")
	if code != 0 || len(f.installs) != 1 || agentChoice(t) != config.AgentOn {
		t.Fatalf("%d %v %s", code, f.installs, out)
	}
}

func TestLink_UnsupportedRecordsOffAndSaysWhy(t *testing.T) {
	c := newCLI(t)
	f := useFakeSvc(t)
	f.unsupported = "this computer has no systemd user session"
	out, code := c.link("--agent")
	if code != 0 || len(f.installs) != 0 {
		t.Fatalf("%d %v %s", code, f.installs, out)
	}
	if !strings.Contains(out, "no systemd user session") || !strings.Contains(out, fallbackLine) {
		t.Fatal(out)
	}
	if hs := c.srv.HealthPosts(folderID(t)); len(hs) != 1 || !hs[0].AgentOff || agentChoice(t) != config.AgentOff {
		t.Fatalf("%+v", hs)
	}
}

func TestLink_AgentAndNoAgentRefused(t *testing.T) {
	c := newCLI(t)
	useFakeSvc(t)
	if out, code := c.link("--agent", "--no-agent"); code == 0 {
		t.Fatal(out)
	}
	if _, err := config.Load(); !errors.Is(err, config.ErrNotLinked) {
		t.Fatal("nothing linked")
	}
}

// Unlink stops the background app first, then tells the server with the credential still in
// place, so a pass the app had in flight can't post after the release and undo it.
func TestUnlink_UninstallsThenPostsUnlinkedBeforeCredentialsGo(t *testing.T) {
	c := newCLI(t)
	f := useFakeSvc(t)
	c.link("--agent")
	id := folderID(t)
	host := c.srv.ExchangeHost
	postedAtUninstall := -1
	f.onUninstall = func() {
		postedAtUninstall, _, _ = countPosts(c.srv.HealthPosts(id))
	}
	before := len(c.srv.Events())
	out, code := c.run("unlink")
	if code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	if f.uninstalls != 1 || postedAtUninstall != 0 {
		t.Fatalf("uninstalls %d, unlinked posts at uninstall %d", f.uninstalls, postedAtUninstall)
	}
	if got := c.srv.Events()[before:]; len(got) != 1 || got[0] != "health unlinked test-token" {
		t.Fatalf("events %v, want one unlinked post with the credential", got)
	}
	if _, err := creds.Load(host); err == nil {
		t.Fatal("credential removed after")
	}
}

func TestUnlink_HealthFailureDoesNotBlock(t *testing.T) {
	c := newCLI(t)
	f := useFakeSvc(t)
	c.link("--no-agent")
	c.srv.FailNext("health", 503, "unavailable")
	if out, code := c.run("unlink"); code != 0 || f.uninstalls != 1 {
		t.Fatalf("%d %d %s", code, f.uninstalls, out)
	}
	if _, err := config.Load(); !errors.Is(err, config.ErrNotLinked) {
		t.Fatal("still unlinked")
	}
}

func TestAgentInstall_NeedsLinkedFolder(t *testing.T) {
	newCLI(t)
	f := useFakeSvc(t)
	out, code := (&cli{t: t}).run("agent", "install")
	if code != 8 || len(f.installs) != 0 || !strings.Contains(out, "bridget link") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestAgentInstallThenUninstall(t *testing.T) {
	c := newCLI(t)
	f := useFakeSvc(t)
	c.link("--no-agent")
	out, code := c.run("agent", "install")
	if code != 0 || len(f.installs) != 1 || agentChoice(t) != config.AgentOn || strings.Count(strings.TrimSpace(out), "\n") != 0 {
		t.Fatalf("one line: %d %s", code, out)
	}
	out, code = c.run("agent", "status")
	if code != 0 || !strings.Contains(out, "installed and running") || !strings.Contains(out, "the background app is off") {
		t.Fatalf("%d %s", code, out)
	}
	out, code = c.run("agent", "uninstall")
	if code != 0 || f.uninstalls != 1 || agentChoice(t) != config.AgentOff || !strings.Contains(out, "off") {
		t.Fatalf("%d %s", code, out)
	}
	if _, off, _ := countPosts(c.srv.HealthPosts(folderID(t))); off != 2 {
		t.Fatalf("link --no-agent and uninstall each post agent_off, got %d", off)
	}
	out, _ = c.run("agent", "status")
	if !strings.Contains(out, "not installed") {
		t.Fatal(out)
	}
	if strings.Contains(out, "_") {
		t.Fatalf("no internal codes: %s", out)
	}
}

func TestAgentInstall_FailureSaysFallback(t *testing.T) {
	c := newCLI(t)
	f := useFakeSvc(t)
	c.link("--no-agent")
	f.installErr = errors.New("boom")
	out, code := c.run("agent", "install")
	if code != 1 || !strings.Contains(out, fallbackLine) || agentChoice(t) != config.AgentOff {
		t.Fatalf("%d %s %q", code, out, agentChoice(t))
	}
}

func TestStatus_ShowsAgent(t *testing.T) {
	c := newCLI(t)
	useFakeSvc(t)
	c.link("--agent")
	out, _ := c.run("status")
	if !strings.Contains(out, "Background app: on and running") {
		t.Fatal(out)
	}
	out, _ = c.run("status", "--json")
	if !strings.Contains(out, `"agent"`) || !strings.Contains(out, `"running":true`) && !strings.Contains(out, `"running": true`) {
		t.Fatal(out)
	}
}

func TestAgentQuestionNamesSource(t *testing.T) {
	old := version.Version
	t.Cleanup(func() { version.Version = old })
	version.Version = "0.3.0"
	want := "Ask the user: Bridget can also run a small background app that keeps this folder in sync within about a minute, even with your AI apps closed. It's not required. If yes, run `bridget agent install`. If not now, run `bridget agent uninstall` (records that they chose not to, so nothing nags). To check its code first, read https://github.com/aiblewmymind/bridget-cli/tree/v0.3.0."
	if agentQuestion() != want {
		t.Fatalf("%q", agentQuestion())
	}
	version.Version = "0.0.0-dev"
	if !strings.HasSuffix(agentQuestion(), "read https://github.com/aiblewmymind/bridget-cli.") {
		t.Fatalf("%q", agentQuestion())
	}
}

// "Not now" from agentQuestion: uninstall with nothing installed still records agent_off.
func TestAgentUninstall_NothingInstalledRecordsOff(t *testing.T) {
	c := newCLI(t)
	f := useFakeSvc(t)
	c.link()
	if agentChoice(t) != "" || len(c.srv.HealthPosts(folderID(t))) != 0 {
		t.Fatal("no answer yet")
	}
	for i := 1; i <= 2; i++ {
		out, code := c.run("agent", "uninstall")
		if code != 0 || agentChoice(t) != config.AgentOff {
			t.Fatalf("run %d: %d %q %s", i, code, agentChoice(t), out)
		}
		if _, off, _ := countPosts(c.srv.HealthPosts(folderID(t))); off != i {
			t.Fatalf("run %d posts agent_off: %d", i, off)
		}
	}
	if len(f.installs) != 0 || f.uninstalls != 2 {
		t.Fatal(f.installs, f.uninstalls)
	}
}

// A same-folder relink stops a running background app before the old credential's unlinked
// post, so the app can't post after the release. With no new answer the app was
// on, so it is started again once the link completes, without asking again.
func TestLink_RelinkStopsAppBeforeReleaseAndRestartsIt(t *testing.T) {
	c := newCLI(t)
	f := useFakeSvc(t)
	if out, code := c.link("--agent"); code != 0 {
		t.Fatalf("link: %d %s", code, out)
	}
	c.srv.OldTokens = []string{c.srv.Token}
	c.srv.Token = "new-token"
	before := len(c.srv.Events())
	var atUninstall []string
	f.onUninstall = func() { atUninstall = c.srv.Events()[before:] }
	out, code := c.link()
	if code != 0 {
		t.Fatalf("relink: %d %s", code, out)
	}
	if f.uninstalls != 1 || len(atUninstall) != 1 || atUninstall[0] != "exchange" {
		t.Fatalf("uninstalls %d, events at uninstall %v: stop after the exchange, before the release", f.uninstalls, atUninstall)
	}
	if got := c.srv.Events()[before:]; len(got) < 2 || got[1] != "health unlinked test-token" {
		t.Fatalf("events %v", got)
	}
	if len(f.installs) != 2 || !f.installed || agentChoice(t) != config.AgentOn {
		t.Fatalf("installs %v installed %v choice %q", f.installs, f.installed, agentChoice(t))
	}
	if strings.Contains(out, "Ask the user: Bridget can also run") {
		t.Fatalf("an app that was on is not asked about again: %s", out)
	}
}

// A relink with --no-agent leaves the stopped app off.
func TestLink_RelinkNoAgentLeavesAppOff(t *testing.T) {
	c := newCLI(t)
	f := useFakeSvc(t)
	c.link("--agent")
	c.srv.OldTokens = []string{c.srv.Token}
	c.srv.Token = "new-token"
	if out, code := c.link("--no-agent"); code != 0 {
		t.Fatalf("relink: %d %s", code, out)
	}
	if len(f.installs) != 1 || f.installed || agentChoice(t) != config.AgentOff {
		t.Fatalf("installs %v installed %v choice %q", f.installs, f.installed, agentChoice(t))
	}
}

// "No" at link removes a registration that is already there before it records agent_off.
func TestLink_NoAgentRemovesExistingRegistration(t *testing.T) {
	c := newCLI(t)
	f := useFakeSvc(t)
	f.installed, f.running = true, true
	offAtUninstall := -1
	f.onUninstall = func() {
		if cfg, err := config.Load(); err == nil {
			_, offAtUninstall, _ = countPosts(c.srv.HealthPosts(cfg.FolderID))
		}
	}
	out, code := c.link("--no-agent")
	if code != 0 || f.uninstalls != 1 || f.installed || offAtUninstall != 0 {
		t.Fatalf("%d uninstalls %d installed %v off at uninstall %d %s", code, f.uninstalls, f.installed, offAtUninstall, out)
	}
	if _, off, _ := countPosts(c.srv.HealthPosts(folderID(t))); off != 1 {
		t.Fatalf("agent_off posts %d", off)
	}
}

// Nothing registered: "no" doesn't call Uninstall.
func TestLink_NoAgentNothingRegisteredSkipsUninstall(t *testing.T) {
	c := newCLI(t)
	f := useFakeSvc(t)
	if _, code := c.link("--no-agent"); code != 0 || f.uninstalls != 0 {
		t.Fatalf("%d uninstalls %d", code, f.uninstalls)
	}
}

// After installing, link checks the app is running and says so plainly when it isn't.
func TestLink_AgentInstalledButNotRunningSaysSo(t *testing.T) {
	c := newCLI(t)
	f := useFakeSvc(t)
	f.notRunning = true
	oldSleep := service.Sleep
	service.Sleep = func(time.Duration) {}
	t.Cleanup(func() { service.Sleep = oldSleep })
	out, code := c.link("--agent")
	if code != 0 || len(f.installs) != 1 {
		t.Fatalf("%d %s", code, out)
	}
	if strings.Contains(out, "background app is on") || !strings.Contains(out, "isn't running yet") || !strings.Contains(out, "bridget agent status") {
		t.Fatal(out)
	}
	if _, _, conds := countPosts(c.srv.HealthPosts(folderID(t))); conds != 0 {
		t.Fatal("link posts no health report after install")
	}
}
