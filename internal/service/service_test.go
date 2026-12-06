package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMain makes the real runner unreachable: a test that forgets stubRun panics instead of
// touching this computer's service manager.
func TestMain(m *testing.M) {
	Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		panic(fmt.Sprintf("test ran an OS tool: %s %v", name, args))
	}
	os.Exit(m.Run())
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	want, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("%s differs from the golden file.\n--- got ---\n%s\n--- want ---\n%s", name, got, want)
	}
}

func TestPlistGolden(t *testing.T) {
	golden(t, "bridget.plist", Plist("/home/ana & co/.amplifiers/bin/bridget", "/home/ana & co/.amplifiers/logs/agent-output.log"))
}

func TestTaskXMLGolden(t *testing.T) {
	golden(t, "bridget-task.xml", TaskXML(`C:\Users\Ana\.amplifiers\bin\bridget.exe`, `LAPTOP\Ana <Admin>`))
}

func TestUnitGolden(t *testing.T) {
	golden(t, "bridget.service", Unit(`/home/ana/my "apps"/100%/bridget`, "/home/ana/.amplifiers/logs/agent-output.log"))
}

// The restart contract lives in these three definitions; pin the load-bearing lines on their own
// so a golden-file regeneration can't drop them unnoticed.
func TestRestartContract(t *testing.T) {
	p := Plist("/b", "/l")
	if !strings.Contains(p, "<key>KeepAlive</key>\n\t<dict>\n\t\t<key>SuccessfulExit</key>\n\t\t<false/>") {
		t.Fatal("plist must restart only on a non-zero exit")
	}
	x := TaskXML(`C:\b.exe`, `U`)
	for _, s := range []string{
		"<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>",
		"<RunLevel>LeastPrivilege</RunLevel>",
		"<LogonTrigger>\n      <Repetition>\n        <Interval>PT1M</Interval>\n        <StopAtDurationEnd>false</StopAtDurationEnd>\n      </Repetition>",
		"<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>",
		"<Hidden>true</Hidden>",
	} {
		if !strings.Contains(x, s) {
			t.Fatalf("task XML lacks %s", s)
		}
	}
	// No Duration: the repetition runs indefinitely. RestartOnFailure doesn't fire on an exit
	// code, so it must not be relied on.
	for _, s := range []string{"<Duration>", "<RestartOnFailure>"} {
		if strings.Contains(x, s) {
			t.Fatalf("task XML must not contain %s", s)
		}
	}
	if !strings.Contains(Unit("/b", "/l"), "\nRestart=on-failure\n") {
		t.Fatal("unit must restart on failure")
	}
}

func TestLastHealthRoundTrip(t *testing.T) {
	t.Setenv("BRIDGET_HOME", t.TempDir())
	if _, ok := LoadLastHealth(); ok {
		t.Fatal("none yet")
	}
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	if err := SaveLastHealth(LastHealth{At: at, Status: "agent_off", Sent: true}); err != nil {
		t.Fatal(err)
	}
	h, ok := LoadLastHealth()
	if !ok || h.Status != "agent_off" || !h.At.Equal(at) || !h.Sent {
		t.Fatalf("%+v %v", h, ok)
	}
}

func TestStatusWordsNeverShowCodes(t *testing.T) {
	for _, s := range []string{"ok", "sync_paused", "folder_missing", "permission_needed", "storage_full", "deletes_held", "documents_held", "removals_held", "update_available", "update_failed", "icloud_skipped", "unlinked", "agent_off", "something_new"} {
		if w := StatusWords(s); strings.Contains(w, "_") || w == "" {
			t.Fatalf("%s -> %q", s, w)
		}
	}
}

// call is one recorded OS tool invocation.
type call struct {
	name string
	args []string
}

func (c call) String() string { return c.name + " " + strings.Join(c.args, " ") }

// stubRun replaces Run with a recorder; answer returns (output, error) per command line.
func stubRun(t *testing.T, answer func(line string) (string, error)) *[]call {
	t.Helper()
	var calls []call
	oldRun, oldSleep := Run, Sleep
	Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		c := call{name, args}
		calls = append(calls, c)
		if answer == nil {
			return nil, nil
		}
		out, err := answer(c.String())
		return []byte(out), err
	}
	Sleep = func(time.Duration) {}
	t.Cleanup(func() { Run, Sleep = oldRun, oldSleep })
	return &calls
}

func testHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("BRIDGET_USER_HOME", home)
	t.Setenv("BRIDGET_HOME", filepath.Join(home, ".amplifiers"))
	return home
}
