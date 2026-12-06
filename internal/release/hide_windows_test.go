//go:build windows

package release

import (
	"context"
	"testing"
)

// The verifier and `<staged> version` start without a console window.
func TestCommandHidesWindow(t *testing.T) {
	cmd := command(context.Background(), "bridget-verify.exe", "--env", "prod")
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.HideWindow {
		t.Fatal("the console window isn't hidden")
	}
}
