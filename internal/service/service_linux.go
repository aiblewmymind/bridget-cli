//go:build linux

package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aiblewmymind/bridget-cli/internal/fsutil"
)

type osManager struct{}

// Supported asks the user's systemd instance for its state. A non-zero exit with a state
// ("degraded": some other unit failed; "starting") still means a working user manager; only
// no answer at all (no systemd user session, no bus) is unsupported.
func (osManager) Supported() (bool, string) {
	out, err := run("systemctl", "--user", "is-system-running")
	s := strings.TrimSpace(string(out))
	if err == nil {
		return true, ""
	}
	switch s {
	case "running", "degraded", "starting", "initializing":
		return true, ""
	}
	return false, "this computer has no systemd user session"
}

func (osManager) Install(exe string) error {
	if err := os.MkdirAll(LogDir(), 0o700); err != nil {
		return err
	}
	p := UnitPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := fsutil.WriteAtomic(p, []byte(Unit(exe, OutputLog())), 0o644); err != nil {
		return err
	}
	for _, args := range [][]string{
		{"--user", "daemon-reload"},
		{"--user", "enable", UnitName},
		// restart, not start: a running unit picks up the new definition on a re-install.
		{"--user", "restart", UnitName},
	} {
		if out, err := run("systemctl", args...); err != nil {
			return fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// Uninstall disables and removes the unit before stopping it: when the app uninstalls itself,
// the stop ends this very process, and by then nothing would start it again. From inside the
// app the stop is queued (--no-block): a blocking stop would wait on this very process, which
// exits 0 on its own right after. From outside it blocks, so the app has stopped before the
// caller goes on (unlink posts after it).
func (osManager) Uninstall() error {
	_, _ = run("systemctl", "--user", "disable", UnitName)
	if err := os.Remove(UnitPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, _ = run("systemctl", "--user", "daemon-reload")
	if insideAgent {
		_, _ = run("systemctl", "--user", "--no-block", "stop", UnitName)
		return nil
	}
	_, _ = run("systemctl", "--user", "stop", UnitName)
	return nil
}

func (osManager) Status() (installed, running bool, err error) {
	installed = fsutil.Exists(UnitPath())
	out, _ := run("systemctl", "--user", "is-active", UnitName)
	return installed, strings.TrimSpace(string(out)) == "active", nil
}

// Restart restarts the user unit, which starts the binary on disk.
func (osManager) Restart() error {
	if out, err := run("systemctl", "--user", "restart", UnitName); err != nil {
		return fmt.Errorf("systemctl --user restart %s: %v: %s", UnitName, err, strings.TrimSpace(string(out)))
	}
	return nil
}
