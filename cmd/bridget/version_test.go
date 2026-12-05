package main

import (
	"bytes"
	"fmt"
	"runtime"
	"testing"

	"github.com/aiblewmymind/bridget-cli/internal/version"
)

func TestVersionCommand(t *testing.T) {
	root := newRoot()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"version"})
	if err := root.Execute(); err != nil {
		t.Fatalf("version: %v", err)
	}
	want := fmt.Sprintf("bridget %s %s/%s\n", version.Version, runtime.GOOS, runtime.GOARCH)
	if out.String() != want {
		t.Fatalf("got %q want %q", out.String(), want)
	}
	if exitCode(nil) != 0 {
		t.Fatal("nil error must exit 0")
	}
	if exitCode(exitWith(7, "")) != 7 {
		t.Fatal("exitErr code not propagated")
	}
}
