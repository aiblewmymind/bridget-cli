//go:build linux

package service

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestLinuxInstallWritesUnitAndEnables(t *testing.T) {
	testHome(t)
	calls := stubRun(t, nil)
	if err := (osManager{}).Install("/opt/bridget"); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(UnitPath()); err != nil || string(b) != Unit("/opt/bridget", OutputLog()) {
		t.Fatalf("unit %v %s", err, b)
	}
	got := []string{}
	for _, c := range *calls {
		got = append(got, c.String())
	}
	if strings.Join(got, "|") != "systemctl --user daemon-reload|systemctl --user enable bridget|systemctl --user restart bridget" {
		t.Fatal(got)
	}
}

func TestLinuxSupported(t *testing.T) {
	stubRun(t, func(string) (string, error) { return "degraded\n", errors.New("exit status 1") })
	if ok, _ := (osManager{}).Supported(); !ok {
		t.Fatal("degraded is a working user manager")
	}
	stubRun(t, func(string) (string, error) {
		return "Failed to connect to bus: No medium found\n", errors.New("exit status 1")
	})
	if ok, why := (osManager{}).Supported(); ok || why == "" {
		t.Fatal("no user session")
	}
}

func TestLinuxUninstallRemovesUnitBeforeStop(t *testing.T) {
	testHome(t)
	stubRun(t, nil)
	_ = (osManager{}).Install("/opt/bridget")
	var goneAtStop bool
	stubRun(t, func(line string) (string, error) {
		if strings.HasSuffix(line, "stop bridget") {
			_, err := os.Stat(UnitPath())
			goneAtStop = errors.Is(err, os.ErrNotExist)
		}
		return "", nil
	})
	if err := (osManager{}).Uninstall(); err != nil || !goneAtStop {
		t.Fatal(err, goneAtStop)
	}
}

func TestLinuxRestart(t *testing.T) {
	testHome(t)
	calls := stubRun(t, nil)
	if err := (osManager{}).Restart(); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0].String() != "systemctl --user restart bridget" {
		t.Fatalf("calls %v", *calls)
	}
	stubRun(t, func(string) (string, error) { return "Failed", errors.New("exit status 5") })
	if err := (osManager{}).Restart(); err == nil {
		t.Fatal("a failed restart must be an error")
	}
}

// From inside the app the stop is queued, so the app isn't waiting on its own stop.
func TestLinuxUninstallInsideAgentDoesNotBlock(t *testing.T) {
	testHome(t)
	insideAgent = true
	t.Cleanup(func() { insideAgent = false })
	calls := stubRun(t, nil)
	if err := (osManager{}).Uninstall(); err != nil {
		t.Fatal(err)
	}
	if last := (*calls)[len(*calls)-1].String(); last != "systemctl --user --no-block stop bridget" {
		t.Fatalf("calls %v", *calls)
	}
}
