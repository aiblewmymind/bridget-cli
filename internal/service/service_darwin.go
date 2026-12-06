//go:build darwin

package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/fsutil"
)

type osManager struct{}

func domain() string { return "gui/" + strconv.Itoa(os.Getuid()) }
func target() string { return domain() + "/" + Label }

// notLoaded reports launchctl's "nothing to boot out" answers (3: No such process, 113: Could
// not find specified service).
func notLoaded(out []byte) bool {
	s := strings.ToLower(string(out))
	return strings.Contains(s, "no such process") || strings.Contains(s, "could not find") || strings.Contains(s, "not loaded")
}

func (osManager) Supported() (bool, string) { return true, "" }

func (osManager) Install(exe string) error {
	if err := os.MkdirAll(LogDir(), 0o700); err != nil {
		return err
	}
	p := PlistPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := fsutil.WriteAtomic(p, []byte(Plist(exe, OutputLog())), 0o644); err != nil {
		return err
	}
	if out, err := run("launchctl", "bootout", target()); err != nil && !notLoaded(out) {
		return fmt.Errorf("launchctl bootout: %v: %s", err, strings.TrimSpace(string(out)))
	}
	// A bootout finishes asynchronously; a bootstrap right after can fail with "5: Input/output
	// error" until it has. Retry briefly.
	var last error
	for i := 0; i < 5; i++ {
		out, err := run("launchctl", "bootstrap", domain(), p)
		if err == nil {
			return nil
		}
		last = fmt.Errorf("launchctl bootstrap: %v: %s", err, strings.TrimSpace(string(out)))
		if i < 4 {
			Sleep(500 * time.Millisecond)
		}
	}
	return last
}

// Uninstall removes the plist first, then boots the job out: when the app uninstalls itself,
// the bootout stops this very process, and by then nothing would load it again. From inside
// the app, launchctl would wait for this very process to exit, so the request gets only
// selfStopWait and its outcome is ignored: the plist is gone and the app exits 0 right after,
// which KeepAlive {SuccessfulExit: false} never restarts.
func (osManager) Uninstall() error {
	if err := os.Remove(PlistPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if insideAgent {
		_, _ = runWithin(selfStopWait, "launchctl", "bootout", target())
		return nil
	}
	if out, err := run("launchctl", "bootout", target()); err != nil && !notLoaded(out) {
		return fmt.Errorf("launchctl bootout: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (osManager) Status() (installed, running bool, err error) {
	installed = fsutil.Exists(PlistPath())
	out, perr := run("launchctl", "print", target())
	if perr != nil {
		return installed, false, nil
	}
	return installed, strings.Contains(string(out), "state = running"), nil
}

// Restart kills the running app and starts it again (kickstart -k).
func (osManager) Restart() error {
	if out, err := run("launchctl", "kickstart", "-k", target()); err != nil {
		return fmt.Errorf("launchctl kickstart: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
