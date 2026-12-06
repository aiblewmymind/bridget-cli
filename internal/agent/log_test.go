package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLogWritesLines(t *testing.T) {
	p := filepath.Join(t.TempDir(), "logs", "agent.log")
	l := OpenLog(p)
	l.Printf("pass (%s): ok", "hourly")
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil || !strings.Contains(string(b), "pass (hourly): ok\n") {
		t.Fatalf("log %q err %v", b, err)
	}
	var nilLog *Log
	nilLog.Printf("x")
	if err := nilLog.Close(); err != nil {
		t.Fatal(err)
	}
}
