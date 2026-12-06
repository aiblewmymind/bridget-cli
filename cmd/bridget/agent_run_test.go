package main

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/agent"
	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/creds"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
	"github.com/aiblewmymind/bridget-cli/internal/release"
	"github.com/aiblewmymind/bridget-cli/internal/service"
	"github.com/aiblewmymind/bridget-cli/internal/version"
)

func TestAgentExit(t *testing.T) {
	if code := exitCode(agentExit(agent.ErrRestart, nil)); code != agent.ExitRestart {
		t.Fatalf("restart exits %d", code)
	}
	for _, err := range []error{nil, context.Canceled} {
		if code := exitCode(agentExit(err, nil)); code != 0 {
			t.Fatalf("%v exits %d", err, code)
		}
	}
	if code := exitCode(agentExit(errors.New("boom"), nil)); code != 1 {
		t.Fatalf("an unexpected error exits %d", code)
	}
}

// Not linked: the loop removes the registration and exits 0 (stay stopped), logging why.
func TestAgentRun_NotLinkedUninstallsAndExitsZero(t *testing.T) {
	c := newCLI(t)
	svc := useFakeSvc(t)
	out, code := c.run("agent", "run")
	if code != 0 || svc.uninstalls != 1 {
		t.Fatalf("code %d uninstalls %d out %q", code, svc.uninstalls, out)
	}
	b, err := os.ReadFile(agent.LogPath())
	if err != nil || !strings.Contains(string(b), "no longer linked") {
		t.Fatalf("log %q err %v", b, err)
	}
}

// runAgentTicks runs the real loop against the fake server for n ticks without waiting.
func runAgentTicks(t *testing.T, n int) error {
	t.Helper()
	d := agentDeps(nil, newAgentUpdater())
	ticks := 0
	d.Sleep = func(ctx context.Context, _ time.Duration) error {
		ticks++
		if ticks >= n {
			return context.Canceled
		}
		return nil
	}
	return agent.Run(context.Background(), d)
}

// The wiring end to end: a background pass against the fake server, then a health report.
func TestAgentRun_PassesAndReportsHealth(t *testing.T) {
	c := newCLI(t)
	useFakeSvc(t)
	if out, code := c.link("--no-agent"); code != 0 {
		t.Fatalf("link: %d %s", code, out)
	}
	c.write("notes.md", "hello") // a local edit the background pass uploads
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	before := len(c.srv.HealthPosts(cfg.FolderID))
	if err := runAgentTicks(t, 2); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v", err)
	}
	posts := c.srv.HealthPosts(cfg.FolderID)
	if len(posts) != before+1 || posts[len(posts)-1].Conditions == nil {
		t.Fatalf("health posts %+v (before %d)", posts, before)
	}
	if got := c.srv.Files()["notes.md"]; got != "hello" {
		t.Fatalf("the background pass didn't upload notes.md: %q", got)
	}
	h, ok := service.LoadLastHealth()
	if !ok || h.Status != "ok" || !h.Sent {
		t.Fatalf("last health %+v", h)
	}
}

// Signed out (no credential): stay stopped.
func TestAgentRun_SignedOutUninstalls(t *testing.T) {
	c := newCLI(t)
	svc := useFakeSvc(t)
	if out, code := c.link("--no-agent"); code != 0 {
		t.Fatalf("link: %d %s", code, out)
	}
	cfg, _ := config.Load()
	if err := creds.Remove(cfg.ContextHost); err != nil {
		t.Fatal(err)
	}
	if err := runAgentTicks(t, 5); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	if svc.uninstalls != 1 {
		t.Fatalf("uninstalls %d", svc.uninstalls)
	}
}

// A credential that can't be read (not missing) is transient: back off, never uninstall.
func TestAgentRun_CredentialReadErrorDoesNotUninstall(t *testing.T) {
	c := newCLI(t)
	svc := useFakeSvc(t)
	if out, code := c.link("--no-agent"); code != 0 {
		t.Fatalf("link: %d %s", code, out)
	}
	p := paths.Credentials()
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p, 0o700); err != nil { // reading it now fails with an I/O error
		t.Fatal(err)
	}
	if err := runAgentTicks(t, 5); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v", err)
	}
	if svc.uninstalls != 0 {
		t.Fatal("a credential read error uninstalled the app")
	}
}

// The crash-loop guard end to end: the third start of a freshly installed version within its
// window restores bridget.prev, reports update_failed{version, "crashed after update"} and
// exits ExitRestart.
func TestAgentRun_CrashLoopRollsBackAndExitsRestart(t *testing.T) {
	c := newCLI(t)
	useFakeSvc(t)
	if out, code := c.link("--no-agent"); code != 0 {
		t.Fatalf("link: %d %s", code, out)
	}
	os.MkdirAll(paths.Bin(), 0o755)
	os.WriteFile(release.Installed(runtime.GOOS), []byte("bad new"), 0o755)
	os.WriteFile(release.Previous(runtime.GOOS), []byte("good old"), 0o755)
	now := time.Now().UTC()
	agent.SaveUpdateRecord(agent.UpdateRecord{Version: version.Version, Updated: now.Add(-time.Minute), Started: []time.Time{now.Add(-50 * time.Second), now.Add(-20 * time.Second)}})
	out, code := c.run("agent", "run")
	if code != agent.ExitRestart {
		t.Fatalf("code %d out %q", code, out)
	}
	if b, _ := os.ReadFile(release.Installed(runtime.GOOS)); string(b) != "good old" {
		t.Fatalf("installed %q", b)
	}
	rec, _ := agent.LoadUpdateRecord()
	if rec.BadVersion != version.Version {
		t.Fatalf("record %+v", rec)
	}
	cfg, _ := config.Load()
	posts := c.srv.HealthPosts(cfg.FolderID)
	last := posts[len(posts)-1]
	if last.Conditions == nil || last.Conditions.UpdateFailed == nil || last.Conditions.UpdateFailed.Version != version.Version || last.Conditions.UpdateFailed.Reason != "crashed after update" {
		t.Fatalf("health %+v", last)
	}
}
