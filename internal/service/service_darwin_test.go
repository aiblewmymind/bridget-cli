//go:build darwin

package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDarwinInstallWritesPlistAndBootstraps(t *testing.T) {
	testHome(t)
	calls := stubRun(t, func(line string) (string, error) {
		if strings.HasPrefix(line, "launchctl bootout") {
			return "Boot-out failed: 3: No such process", errors.New("exit status 3")
		}
		return "", nil
	})
	if err := (osManager{}).Install("/opt/bridget"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(PlistPath())
	if err != nil || string(b) != Plist("/opt/bridget", OutputLog()) {
		t.Fatalf("plist %v\n%s", err, b)
	}
	uid := os.Getuid()
	want := []string{
		fmt.Sprintf("launchctl bootout gui/%d/%s", uid, Label),
		fmt.Sprintf("launchctl bootstrap gui/%d %s", uid, PlistPath()),
	}
	if len(*calls) != 2 || (*calls)[0].String() != want[0] || (*calls)[1].String() != want[1] {
		t.Fatalf("calls %v, want %v", *calls, want)
	}
	if fi, err := os.Stat(LogDir()); err != nil || !fi.IsDir() {
		t.Fatal("log dir")
	}
}

func TestDarwinInstallRetriesBootstrapThenFails(t *testing.T) {
	testHome(t)
	calls := stubRun(t, func(line string) (string, error) {
		if strings.HasPrefix(line, "launchctl bootstrap") {
			return "Bootstrap failed: 5: Input/output error", errors.New("exit status 5")
		}
		return "", nil
	})
	sleeps := 0
	Sleep = func(time.Duration) { sleeps++ }
	err := (osManager{}).Install("/opt/bridget")
	if err == nil || !strings.Contains(err.Error(), "Input/output error") {
		t.Fatalf("err %v", err)
	}
	if sleeps != 4 {
		t.Fatalf("no sleep after the last attempt: %d sleeps", sleeps)
	}
	if len(*calls) != 6 {
		t.Fatalf("1 bootout + 5 bootstraps, got %v", *calls)
	}
}

func TestDarwinInstallRealBootoutErrorStops(t *testing.T) {
	testHome(t)
	stubRun(t, func(line string) (string, error) {
		return "Boot-out failed: 1: Operation not permitted", errors.New("exit status 1")
	})
	if err := (osManager{}).Install("/opt/bridget"); err == nil {
		t.Fatal("want error")
	}
}

func TestDarwinUninstallRemovesPlistBeforeBootout(t *testing.T) {
	testHome(t)
	stubRun(t, nil)
	if err := (osManager{}).Install("/opt/bridget"); err != nil {
		t.Fatal(err)
	}
	var plistGoneAtBootout bool
	calls := stubRun(t, func(line string) (string, error) {
		if strings.HasPrefix(line, "launchctl bootout") {
			_, err := os.Stat(PlistPath())
			plistGoneAtBootout = errors.Is(err, os.ErrNotExist)
		}
		return "", nil
	})
	if err := (osManager{}).Uninstall(); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || !plistGoneAtBootout {
		t.Fatalf("calls %v, plist gone at bootout %v", *calls, plistGoneAtBootout)
	}
	// Idempotent: nothing installed, nothing loaded.
	stubRun(t, func(string) (string, error) {
		return "Could not find specified service", errors.New("exit status 113")
	})
	if err := (osManager{}).Uninstall(); err != nil {
		t.Fatal(err)
	}
}

func TestDarwinStatus(t *testing.T) {
	testHome(t)
	stubRun(t, func(string) (string, error) { return "", errors.New("exit status 113") })
	if inst, run, err := (osManager{}).Status(); inst || run || err != nil {
		t.Fatal(inst, run, err)
	}
	stubRun(t, nil)
	_ = (osManager{}).Install("/opt/bridget")
	stubRun(t, func(string) (string, error) { return "gui/501/com.aiblewmymind.bridget = {\n\tstate = running\n}", nil })
	if inst, run, err := (osManager{}).Status(); !inst || !run || err != nil {
		t.Fatal(inst, run, err)
	}
}

func TestDarwinRestartKickstarts(t *testing.T) {
	testHome(t)
	calls := stubRun(t, nil)
	if err := (osManager{}).Restart(); err != nil {
		t.Fatal(err)
	}
	want := "launchctl kickstart -k gui/" + strconv.Itoa(os.Getuid()) + "/com.aiblewmymind.bridget"
	if len(*calls) != 1 || (*calls)[0].String() != want {
		t.Fatalf("calls %v", *calls)
	}
	stubRun(t, func(string) (string, error) { return "Could not find service", errors.New("exit status 113") })
	if err := (osManager{}).Restart(); err == nil {
		t.Fatal("a failed kickstart must be an error")
	}
}

// From inside the app the bootout gets only selfStopWait and its outcome is ignored, so the app
// exits promptly instead of waiting on its own stop.
func TestDarwinUninstallInsideAgentReturnsPromptly(t *testing.T) {
	testHome(t)
	stubRun(t, nil)
	if err := (osManager{}).Install("/opt/bridget"); err != nil {
		t.Fatal(err)
	}
	insideAgent = true
	t.Cleanup(func() { insideAgent = false })
	var budget time.Duration
	var lines []string
	Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		lines = append(lines, name+" "+strings.Join(args, " "))
		if dl, ok := ctx.Deadline(); ok {
			budget = time.Until(dl)
		}
		return nil, context.DeadlineExceeded // launchctl still waiting on this process
	}
	if err := (osManager{}).Uninstall(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(PlistPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("plist removed")
	}
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "launchctl bootout") || budget <= 0 || budget > selfStopWait {
		t.Fatalf("calls %v, budget %v", lines, budget)
	}
}
