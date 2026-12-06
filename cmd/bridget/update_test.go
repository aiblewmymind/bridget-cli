package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/agent"
	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
	"github.com/aiblewmymind/bridget-cli/internal/release"
)

// updateWorld links a folder and points it at a loopback release channel offering latest. The
// verifier and the staged `version` run are stubbed to accept it (no real release server, no
// real verifier).
func updateWorld(t *testing.T, latest string) (*cli, *fakeSvc) {
	t.Helper()
	c := newCLI(t)
	svc := useFakeSvc(t)
	if out, code := c.link("--no-agent"); code != 0 {
		t.Fatalf("link: %d %s", code, out)
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	plat := runtime.GOOS + "-" + runtime.GOARCH + ext
	verifier := []byte("verifier")
	sum := sha256.Sum256(verifier)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bridget/verify-pins.json":
			fmt.Fprintf(w, `{"version":"v1","sha256":{"%s_%s":"%s"}}`, runtime.GOOS, runtime.GOARCH, hex.EncodeToString(sum[:]))
		case "/rel/dev/verify/v1/bridget-verify-" + plat:
			w.Write(verifier)
		case "/rel/dev/latest.json":
			fmt.Fprintf(w, `{"version":%q}`, latest)
		case "/rel/dev/" + latest + "/release.json", "/rel/dev/" + latest + "/release.json.sigstore.json":
			w.Write([]byte("{}"))
		case "/rel/dev/" + latest + "/bridget-" + plat:
			w.Write([]byte("program " + latest))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	old := newReleaseClient
	newReleaseClient = func() *release.Client {
		rc := old()
		rc.Run = func(context.Context, string, ...string) ([]byte, error) { return []byte(latest + "\n"), nil }
		rc.RunStaged = func(context.Context, string) ([]byte, error) {
			return []byte("bridget " + latest + " " + runtime.GOOS + "/" + runtime.GOARCH + "\n"), nil
		}
		return rc
	}
	t.Cleanup(func() { newReleaseClient = old })
	oldNow := updateNow
	updateNow = func() time.Time { return time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { updateNow = oldNow })
	cfg, _ := config.Load()
	cfg.Server, cfg.Releases, cfg.Env = ts.URL, ts.URL+"/rel/dev/", "dev"
	config.Save(cfg)
	os.MkdirAll(paths.Bin(), 0o755)
	os.WriteFile(release.Installed(runtime.GOOS), []byte("program old"), 0o755)
	return c, svc
}

func installedBinary(t *testing.T) string {
	t.Helper()
	b, _ := os.ReadFile(release.Installed(runtime.GOOS))
	return string(b)
}

// A8 + A6: `bridget update` installs, arms the crash guard (agent-update.json: version and
// time, starts cleared) and restarts an installed background app.
func TestUpdate_ArmsCrashGuardAndRestartsAgent(t *testing.T) {
	c, svc := updateWorld(t, "99.0.0")
	svc.installed = true
	agent.SaveUpdateRecord(agent.UpdateRecord{Started: []time.Time{time.Now()}})
	out, code := c.run("update")
	if code != 0 || !strings.Contains(out, "Bridget is now 99.0.0.") {
		t.Fatalf("%d %s", code, out)
	}
	if got := installedBinary(t); got != "program 99.0.0" {
		t.Fatalf("installed %q", got)
	}
	rec, err := agent.LoadUpdateRecord()
	if err != nil || rec.Version != "99.0.0" || !rec.Updated.Equal(time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)) || len(rec.Started) != 0 {
		t.Fatalf("record %+v %v", rec, err)
	}
	if svc.restarts != 1 {
		t.Fatalf("restarts %d, want 1", svc.restarts)
	}
	if strings.Contains(out, restartLine) {
		t.Fatalf("a successful restart printed the fallback line: %s", out)
	}
}

// No background app installed: nothing to restart, nothing printed about it.
func TestUpdate_NoAgentNoRestart(t *testing.T) {
	c, svc := updateWorld(t, "99.0.0")
	if out, code := c.run("update"); code != 0 || strings.Contains(out, restartLine) {
		t.Fatalf("%d %s", code, out)
	}
	if svc.restarts != 0 {
		t.Fatalf("restarted an app that isn't installed")
	}
}

// A6: a failed restart still succeeds and says how to restart.
func TestUpdate_FailedRestartStillSucceeds(t *testing.T) {
	c, svc := updateWorld(t, "99.0.0")
	svc.installed = true
	svc.restartErr = errors.New("launchctl kickstart: exit status 113")
	out, code := c.run("update")
	if code != 0 || !strings.Contains(out, "Bridget is now 99.0.0.") || !strings.Contains(out, restartLine) {
		t.Fatalf("%d %s", code, out)
	}
	if installedBinary(t) != "program 99.0.0" {
		t.Fatal("not installed")
	}
}

// A8: the version a rollback refused isn't installed without --force; with it, it installs
// and its crash guard is armed again.
func TestUpdate_RefusesBadVersionWithoutForce(t *testing.T) {
	c, svc := updateWorld(t, "99.0.0")
	svc.installed = true
	agent.SaveUpdateRecord(agent.UpdateRecord{BadVersion: "99.0.0"})
	out, code := c.run("update")
	if code == 0 || !strings.Contains(out, "stopped working on this computer") || !strings.Contains(out, "--force") {
		t.Fatalf("%d %s", code, out)
	}
	if installedBinary(t) != "program old" || svc.restarts != 0 {
		t.Fatalf("installed or restarted anyway (restarts %d)", svc.restarts)
	}
	out, code = c.run("update", "--force")
	if code != 0 || installedBinary(t) != "program 99.0.0" {
		t.Fatalf("--force: %d %s", code, out)
	}
	if rec, _ := agent.LoadUpdateRecord(); rec.Version != "99.0.0" || rec.BadVersion != "" {
		t.Fatalf("record %+v", rec)
	}
	if svc.restarts != 1 {
		t.Fatalf("restarts %d", svc.restarts)
	}
}

// A version newer than the refused one installs without --force.
func TestUpdate_NewerThanBadVersionInstalls(t *testing.T) {
	c, _ := updateWorld(t, "99.0.1")
	agent.SaveUpdateRecord(agent.UpdateRecord{BadVersion: "99.0.0"})
	if out, code := c.run("update"); code != 0 || installedBinary(t) != "program 99.0.1" {
		t.Fatalf("%d %s", code, out)
	}
	if rec, _ := agent.LoadUpdateRecord(); rec.BadVersion != "99.0.0" || rec.Version != "99.0.1" {
		t.Fatalf("record %+v", rec)
	}
}

// A7: an update already running (the apply lock held) refuses this one.
func TestUpdate_LockHeldRefuses(t *testing.T) {
	c, _ := updateWorld(t, "99.0.0")
	other := newReleaseClient()
	other.RunStaged = func(ctx context.Context, path string) ([]byte, error) {
		out, code := c.run("update")
		if code == 0 || !strings.Contains(out, "Another Bridget update is running") {
			t.Errorf("concurrent update: %d %s", code, out)
		}
		return []byte("bridget 99.0.0 x\n"), nil
	}
	cfg, _ := config.Load()
	if err := other.Apply(context.Background(), cfg.Server, cfg.Releases, "99.0.0", cfg.Env, ""); err != nil {
		t.Fatal(err)
	}
}

func TestAgentAutoUpdateOnOff(t *testing.T) {
	c := newCLI(t)
	useFakeSvc(t)
	if out, code := c.run("agent", "auto-update", "on"); code != 8 {
		t.Fatalf("not linked: %d %s", code, out)
	}
	c.link("--no-agent")
	out, code := c.run("agent", "auto-update", "on")
	if cfg, _ := config.Load(); code != 0 || !cfg.AutoUpdate || !strings.Contains(out, "Automatic updates are on") {
		t.Fatalf("on: %d %s", code, out)
	}
	out, code = c.run("agent", "auto-update", "off")
	if cfg, _ := config.Load(); code != 0 || cfg.AutoUpdate || !strings.Contains(out, "Automatic updates are off") {
		t.Fatalf("off: %d %s", code, out)
	}
	if _, code := c.run("agent", "auto-update", "maybe"); code == 0 {
		t.Fatal("a third answer accepted")
	}
}

func TestAgentInstallAutoUpdate(t *testing.T) {
	c := newCLI(t)
	useFakeSvc(t)
	c.link("--no-agent")
	if out, code := c.run("agent", "install"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	if cfg, _ := config.Load(); cfg.AutoUpdate {
		t.Fatal("install without --auto-update turned automatic updates on")
	}
	if out, code := c.run("agent", "install", "--auto-update"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	if cfg, _ := config.Load(); !cfg.AutoUpdate || cfg.Agent != config.AgentOn {
		t.Fatalf("config %+v", cfg)
	}
}

func TestLinkAutoUpdate(t *testing.T) {
	c := newCLI(t)
	useFakeSvc(t)
	if out, code := c.link("--agent", "--auto-update"); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	if cfg, _ := config.Load(); !cfg.AutoUpdate {
		t.Fatal("link --auto-update not recorded")
	}
	c2 := newCLI(t)
	c2.link("--agent")
	if cfg, _ := config.Load(); cfg.AutoUpdate {
		t.Fatal("automatic updates on by default")
	}
}

// a relink whose exchange fails posts no unlinked: the old link stays intact.
func TestLink_RelinkBadCodeReleasesNothing(t *testing.T) {
	c := newCLI(t)
	if _, code := c.link("--no-agent"); code != 0 {
		t.Fatal("link")
	}
	before := len(c.srv.Events())
	out, code := c.run("link", "bad-code", c.root, "--server", c.srv.URL(), "--no-hook", "--no-agent")
	if code == 0 {
		t.Fatalf("bad code accepted: %s", out)
	}
	for _, e := range c.srv.Events()[before:] {
		if strings.HasPrefix(e, "health unlinked") {
			t.Fatalf("events %v: a failed exchange released the old claim", c.srv.Events()[before:])
		}
	}
}

// A status check that fails can't rule out a running helper: the update still succeeds and
// says how to restart it.
func TestUpdate_StatusErrorPrintsRestartLine(t *testing.T) {
	c, svc := updateWorld(t, "99.0.0")
	svc.statusErr = errors.New("launchctl print: exit status 5")
	out, code := c.run("update")
	if code != 0 || !strings.Contains(out, "Bridget is now 99.0.0.") || !strings.Contains(out, restartLine) {
		t.Fatalf("%d %s", code, out)
	}
	if svc.restarts != 0 {
		t.Fatalf("restarted with an unknown status")
	}
}

// A same-folder relink keeps the automatic-updates choice; a first link takes the flag.
func TestLink_RelinkKeepsAutoUpdate(t *testing.T) {
	c := newCLI(t)
	useFakeSvc(t)
	c.srv.OldTokens = []string{c.srv.Token}
	if _, code := c.link("--no-agent", "--auto-update"); code != 0 {
		t.Fatal("link")
	}
	if out, code := c.link("--no-agent"); code != 0 {
		t.Fatalf("relink: %d %s", code, out)
	}
	if cfg, _ := config.Load(); !cfg.AutoUpdate {
		t.Fatal("relink without --auto-update dropped the choice")
	}
	c.run("agent", "auto-update", "off")
	if out, code := c.link("--no-agent"); code != 0 {
		t.Fatalf("relink: %d %s", code, out)
	}
	if cfg, _ := config.Load(); cfg.AutoUpdate {
		t.Fatal("relink turned automatic updates on")
	}
}
