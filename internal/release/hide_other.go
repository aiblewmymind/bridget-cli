//go:build !windows

package release

import osexec "os/exec"

// hideWindow does nothing outside Windows (no console windows to hide).
func hideWindow(*osexec.Cmd) {}
