//go:build windows

package release

import (
	osexec "os/exec"
	"syscall"
)

// hideWindow starts cmd without a console window.
func hideWindow(cmd *osexec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
}
