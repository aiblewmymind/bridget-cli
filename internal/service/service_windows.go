//go:build windows

package service

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"github.com/aiblewmymind/bridget-cli/internal/fsutil"
)

type osManager struct{}

func (osManager) Supported() (bool, string) { return true, "" }

// utf16LE encodes s as UTF-16 little-endian with a byte-order mark, the encoding `schtasks
// /XML` reads reliably (the XML declares UTF-16).
func utf16LE(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := make([]byte, 2, 2+2*len(u))
	b[0], b[1] = 0xFF, 0xFE
	for _, c := range u {
		b = append(b, byte(c), byte(c>>8))
	}
	return b
}

func (osManager) Install(exe string) error {
	u, err := user.Current()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(LogDir(), 0o700); err != nil {
		return err
	}
	p := TaskXMLPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	if err := fsutil.WriteAtomic(p, utf16LE(TaskXML(exe, u.Username)), 0o600); err != nil {
		return err
	}
	if out, err := run("schtasks", "/Create", "/TN", TaskName, "/XML", p, "/F"); err != nil {
		return fmt.Errorf("schtasks /Create: %v: %s", err, strings.TrimSpace(string(out)))
	}
	// The trigger and its one-minute repetition begin at the next logon, so start it now too.
	// IgnoreNew means an instance already running is not doubled. A failure here would leave a
	// task that starts only at the next login, so it is deleted again.
	if out, err := run("schtasks", "/Run", "/TN", TaskName); err != nil {
		_, _ = run("schtasks", "/Delete", "/TN", TaskName, "/F")
		_ = os.Remove(p)
		return fmt.Errorf("schtasks /Run: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// exists asks schtasks whether the task is registered (exit status only, so it doesn't depend
// on the language of schtasks' messages).
func exists() bool {
	_, err := run("schtasks", "/Query", "/TN", TaskName)
	return err == nil
}

// Uninstall disables the task before ending it, so a task that survives a failed delete never
// starts again (its repetition included). Then it always deletes the task; a delete that fails
// because there is no task is success. From inside the app there is no /End: it would kill
// this very process before the delete ran. The task is deleted while it runs (its running
// instance continues) and the app exits 0 itself right after.
func (osManager) Uninstall() error {
	_, _ = run("schtasks", "/Change", "/TN", TaskName, "/DISABLE")
	if !insideAgent {
		_, _ = run("schtasks", "/End", "/TN", TaskName)
	}
	out, err := run("schtasks", "/Delete", "/TN", TaskName, "/F")
	if err != nil && exists() {
		return fmt.Errorf("schtasks /Delete: %v: %s", err, strings.TrimSpace(string(out)))
	}
	_ = os.Remove(TaskXMLPath())
	return nil
}

// Status queries the task with schtasks (no PowerShell). The CSV's last field is the status;
// it is localised, so "running" is only recognised on an English system (installed is not
// affected).
func (osManager) Status() (installed, running bool, err error) {
	out, qerr := run("schtasks", "/Query", "/TN", TaskName, "/FO", "CSV", "/NH")
	if qerr != nil {
		return false, false, nil
	}
	return true, csvRunning(string(out)), nil
}

// csvRunning reads `"\Bridget","N/A","Running"` lines: any row whose last field is Running.
func csvRunning(out string) bool {
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(strings.TrimSpace(line), ",")
		if len(f) > 0 && strings.EqualFold(strings.Trim(f[len(f)-1], `"`), "Running") {
			return true
		}
	}
	return false
}

// Restart ends the running app; the task's one-minute repetition starts the new binary (never
// schtasks /Run). No running instance counts as success: /End fails then, and the
// next repetition starts the new binary anyway. Only an /End that failed while the task still
// shows as running is an error (the status is localised, so on a non-English system that
// case also counts as success; the app's own hourly executable check restarts it then).
func (osManager) Restart() error {
	out, err := run("schtasks", "/End", "/TN", TaskName)
	if err == nil {
		return nil
	}
	if _, running, _ := (osManager{}).Status(); running {
		return fmt.Errorf("schtasks /End: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
