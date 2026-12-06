//go:build windows

package service

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestWindowsInstallCreatesAndRunsTask(t *testing.T) {
	testHome(t)
	calls := stubRun(t, nil)
	if err := (osManager{}).Install(`C:\b\bridget.exe`); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(TaskXMLPath())
	if err != nil || len(b) < 2 || b[0] != 0xFF || b[1] != 0xFE {
		t.Fatalf("UTF-16LE with BOM: %v", err)
	}
	got := []string{}
	for _, c := range *calls {
		got = append(got, c.String())
	}
	want := "schtasks /Create /TN Bridget /XML " + TaskXMLPath() + " /F|schtasks /Run /TN Bridget"
	if strings.Join(got, "|") != want {
		t.Fatal(got)
	}
}

func TestWindowsUninstallNotInstalledIsFine(t *testing.T) {
	testHome(t)
	calls := stubRun(t, func(string) (string, error) { return "ERROR: cannot find", errors.New("exit status 1") })
	if err := (osManager{}).Uninstall(); err != nil {
		t.Fatal(err)
	}
	var deleted bool
	for _, c := range *calls {
		deleted = deleted || c.String() == "schtasks /Delete /TN Bridget /F"
	}
	if !deleted {
		t.Fatalf("always deletes: %v", *calls)
	}
}

func TestWindowsUninstallDeleteFailureWhileInstalled(t *testing.T) {
	testHome(t)
	stubRun(t, func(line string) (string, error) {
		if strings.HasPrefix(line, "schtasks /Delete") {
			return "ERROR: Access is denied.", errors.New("exit status 1")
		}
		return "", nil
	})
	if err := (osManager{}).Uninstall(); err == nil {
		t.Fatal("want error")
	}
}

func TestWindowsRunFailureDeletesTask(t *testing.T) {
	testHome(t)
	calls := stubRun(t, func(line string) (string, error) {
		if strings.HasPrefix(line, "schtasks /Run") {
			return "ERROR", errors.New("exit status 1")
		}
		return "", nil
	})
	if err := (osManager{}).Install(`C:\b\bridget.exe`); err == nil {
		t.Fatal("want error")
	}
	if last := (*calls)[len(*calls)-1].String(); last != "schtasks /Delete /TN Bridget /F" {
		t.Fatal(*calls)
	}
}

func TestCSVRunning(t *testing.T) {
	if !csvRunning("\"\\\\Bridget\",\"N/A\",\"Running\"\r\n") || csvRunning("\"\\\\Bridget\",\"N/A\",\"Ready\"\r\n") {
		t.Fatal("csv")
	}
}

func TestUTF16LE(t *testing.T) {
	if b := utf16LE("A"); string(b) != "\xff\xfeA\x00" {
		t.Fatalf("%q", b)
	}
}

// Restart ends the task only.
func TestWindowsRestartEndsTask(t *testing.T) {
	testHome(t)
	calls := stubRun(t, nil)
	if err := (osManager{}).Restart(); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0].String() != "schtasks /End /TN Bridget" {
		t.Fatalf("calls %v", *calls)
	}
}

// An /End with no running instance counts as success.
func TestWindowsRestartNoInstanceIsSuccess(t *testing.T) {
	testHome(t)
	stubRun(t, func(line string) (string, error) {
		switch {
		case strings.HasPrefix(line, "schtasks /End"):
			return "ERROR: The task is not running.", errors.New("exit status 1")
		case strings.HasPrefix(line, "schtasks /Query"):
			return `"\Bridget","N/A","Ready"`, nil
		}
		return "", nil
	})
	if err := (osManager{}).Restart(); err != nil {
		t.Fatalf("no running instance: %v", err)
	}
}

func TestWindowsRestartFailsWhileRunning(t *testing.T) {
	testHome(t)
	stubRun(t, func(line string) (string, error) {
		switch {
		case strings.HasPrefix(line, "schtasks /End"):
			return "ERROR: Access is denied.", errors.New("exit status 1")
		case strings.HasPrefix(line, "schtasks /Query"):
			return `"\Bridget","N/A","Running"`, nil
		}
		return "", nil
	})
	if err := (osManager{}).Restart(); err == nil {
		t.Fatal("want error")
	}
}

// From inside the app there is no /End (it would kill the app before the delete ran): the task
// is disabled, then deleted.
func TestWindowsUninstallInsideAgentDeletesWithoutEnd(t *testing.T) {
	testHome(t)
	insideAgent = true
	t.Cleanup(func() { insideAgent = false })
	calls := stubRun(t, nil)
	if err := (osManager{}).Uninstall(); err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, c := range *calls {
		got = append(got, c.String())
	}
	if strings.Join(got, "|") != "schtasks /Change /TN Bridget /DISABLE|schtasks /Delete /TN Bridget /F" {
		t.Fatal(got)
	}
}
