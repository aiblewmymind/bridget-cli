// Package install writes what the program adds outside the linked folder (user-level hooks,
// skills) and the marked block in the folder's AGENTS.md.
package install

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/aiblewmymind/bridget-cli/internal/fsutil"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
)

// ErrUnparseable: the settings file couldn't be read safely; it was left untouched.
var ErrUnparseable = errors.New("settings file left untouched")

// ManualEdit carries the line for the user to add by hand when a file was left untouched.
type ManualEdit struct {
	File string
	Line string
	Hint string // where the line goes, when that needs saying (e.g. Antigravity's flat file)
}

func (m *ManualEdit) Error() string {
	where := ""
	if m.Hint != "" {
		where = " " + m.Hint
	}
	return fmt.Sprintf("%s wasn't changed (it isn't in the expected shape). To start sessions with your context, add this SessionStart hook by hand%s: %s", m.File, where, m.Line)
}

func (m *ManualEdit) Unwrap() error { return ErrUnparseable }

// Hook identifies one AI's hook.
type Hook struct {
	Settings string // settings file path
	Sub      string // "claude-session-start" | "codex-session-start"
}

// ClaudeSettings is ~/.claude/settings.json; CodexHooks is ~/.codex/hooks.json.
func ClaudeSettings() string { return filepath.Join(paths.Home(), ".claude", "settings.json") }
func CodexDir() string       { return filepath.Join(paths.Home(), ".codex") }
func CodexHooks() string     { return filepath.Join(CodexDir(), "hooks.json") }

// Hooks lists the hooks to install on this computer: Claude Code always, Codex when ~/.codex exists.
func Hooks() []Hook {
	hs := []Hook{{ClaudeSettings(), "claude-session-start"}}
	if fi, err := os.Stat(CodexDir()); err == nil && fi.IsDir() {
		hs = append(hs, Hook{CodexHooks(), "codex-session-start"})
	}
	return hs
}

// Command is the stored hook command; it tolerates a missing binary (C22).
func Command(sub, goos string) (shell, command string) {
	if goos == "windows" {
		exe := `$env:USERPROFILE\.amplifiers\bin\bridget.exe`
		return "powershell", fmt.Sprintf(`if (Test-Path "%s") { & "%s" hook %s }`, exe, exe, sub)
	}
	bin := `$HOME/.amplifiers/bin/bridget`
	return "", fmt.Sprintf(`[ -x "%s" ] && "%s" hook %s || true`, bin, bin, sub)
}

// CommandAs is Command for the generic hook: it appends ` --as "<name>"`, the label the AI's
// sessions sync under. The name is one double-quoted argument, so a name that could break out
// of the quotes (double quote, dollar, backtick, backslash) or span lines is rejected.
func CommandAs(sub, goos, name string) (shell, command string, err error) {
	if name == "" || strings.ContainsAny(name, "\"$`\\\r\n") {
		return "", "", fmt.Errorf("the AI name %q can't contain quotes, $, backticks, backslashes or line breaks", name)
	}
	shell, command = Command(sub, goos)
	command = strings.TrimSuffix(command, " || true")
	suffix := fmt.Sprintf(` --as "%s"`, name)
	if goos == "windows" {
		return shell, strings.TrimSuffix(command, " }") + suffix + " }", nil
	}
	return shell, command + suffix + " || true", nil
}

func ourEntry(sub, goos string) *node {
	shell, command := Command(sub, goos)
	h := obj()
	h.set("type", scalar("command"))
	if shell != "" {
		h.set("shell", scalar(shell))
	}
	h.set("command", scalar(command))
	h.set("timeout", scalar(20))
	hooks := &node{kind: 'a', items: []*node{h}}
	e := obj()
	e.set("hooks", hooks)
	return e
}

func isOurs(h *node) bool {
	if h == nil || h.kind != 'o' {
		return false
	}
	c, _ := h.vals["command"].str()
	return strings.Contains(c, "bridget") && (strings.Contains(c, " hook claude-session-start") || strings.Contains(c, " hook codex-session-start"))
}

// shapeOK checks hooks / hooks.SessionStart are the documented shape.
func shapeOK(root *node) bool {
	if root.kind != 'o' {
		return false
	}
	hooks, ok := root.vals["hooks"]
	if !ok {
		return true
	}
	if hooks.kind != 'o' {
		return false
	}
	ss, ok := hooks.vals["SessionStart"]
	if !ok {
		return true
	}
	if ss.kind != 'a' {
		return false
	}
	for _, e := range ss.items {
		if e.kind != 'o' {
			return false
		}
		hh, ok := e.vals["hooks"]
		if !ok || hh.kind != 'a' {
			return false
		}
	}
	return true
}

// merge returns the new content: our entries removed, then (when add) ours appended.
func merge(content []byte, sub, goos string, add bool) ([]byte, bool, error) {
	var root *node
	indent := "  "
	if len(bytes.TrimSpace(content)) == 0 {
		root = obj()
	} else {
		var err error
		root, err = parseJSON(content)
		if err != nil || !shapeOK(root) {
			return nil, false, ErrUnparseable
		}
		indent = detectIndent(content)
	}
	hooks, ok := root.vals["hooks"]
	if !ok {
		if !add {
			return content, false, nil
		}
		hooks = obj()
		root.set("hooks", hooks)
	}
	ss, ok := hooks.vals["SessionStart"]
	if !ok {
		if !add {
			return content, false, nil
		}
		ss = &node{kind: 'a'}
		hooks.set("SessionStart", ss)
	}
	var kept []*node
	changed := false
	for _, e := range ss.items {
		hh := e.vals["hooks"]
		var rest []*node
		for _, h := range hh.items {
			if isOurs(h) {
				changed = true
				continue
			}
			rest = append(rest, h)
		}
		if len(rest) == 0 && len(hh.items) > 0 {
			continue // an entry that held only ours
		}
		hh.items = rest
		kept = append(kept, e)
	}
	ss.items = kept
	if add {
		ss.items = append(ss.items, ourEntry(sub, goos))
		changed = true
	} else if len(ss.items) == 0 {
		hooks.del("SessionStart")
		if len(hooks.keys) == 0 {
			root.del("hooks")
		}
	}
	return root.encode(indent), changed, nil
}

// mergeFunc returns a hook file's new content: ours removed, then (when add) ours added.
type mergeFunc func(content []byte, add bool) ([]byte, bool, error)

// apply edits one hook file safely: the symlink target is edited (the link stays), the
// target's mode is kept, a concurrent edit triggers one re-merge, the old content goes to
// <file>.bridget-bak, and a file in an unexpected shape is left untouched (manual() is the
// line the user adds by hand instead).
func apply(file string, add bool, mergeFn mergeFunc, manual func() string) error {
	target := file
	if t, err := filepath.EvalSymlinks(file); err == nil {
		target = t
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if fi, err := os.Lstat(file); err == nil && fi.Mode()&os.ModeSymlink != 0 && target == file {
		return &ManualEdit{File: file, Line: manual()} // dangling link: don't replace it
	}
	for attempt := 0; attempt < 2; attempt++ {
		old, err := os.ReadFile(target)
		exists := err == nil
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if !exists && !add {
			return nil
		}
		next, changed, err := mergeFn(old, add)
		if err != nil {
			return &ManualEdit{File: file, Line: manual()}
		}
		if !changed || (exists && bytes.Equal(next, old)) {
			return nil
		}
		mode := os.FileMode(0o644)
		if fi, err := os.Stat(target); err == nil {
			mode = fi.Mode().Perm()
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		tmp, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".bridget-*")
		if err != nil {
			return err
		}
		tmpName := tmp.Name()
		_, werr := tmp.Write(next)
		serr := tmp.Sync()
		cerr := tmp.Close()
		if werr != nil || serr != nil || cerr != nil {
			os.Remove(tmpName)
			return errors.Join(werr, serr, cerr)
		}
		_ = os.Chmod(tmpName, mode)
		// Re-read the target: another tool may have written it since we parsed.
		now, _ := os.ReadFile(target)
		if sha256.Sum256(now) != sha256.Sum256(old) {
			os.Remove(tmpName)
			if attempt == 0 {
				continue
			}
			return &ManualEdit{File: file, Line: manual()}
		}
		if exists {
			_ = fsutil.WriteAtomic(target+".bridget-bak", old, mode)
		}
		if err := fsutil.Rename(tmpName, target); err != nil {
			os.Remove(tmpName)
			return err
		}
		return nil
	}
	return nil
}

// apply installs (add) or removes this Claude/Codex hook in its settings file.
func (h Hook) apply(goos string, add bool) error {
	return apply(h.Settings, add,
		func(c []byte, add bool) ([]byte, bool, error) { return merge(c, h.Sub, goos, add) },
		func() string { return manualLine(h.Sub, goos) })
}

func manualLine(sub, goos string) string {
	return string(bytes.TrimSpace(ourEntry(sub, goos).encode("")))
}

// InstallHooks merges our SessionStart hook into every hook file for this computer: Claude
// Code always, Codex when ~/.codex exists, Antigravity when ~/.gemini/config exists (not on
// Windows; see installHooks).
func InstallHooks() error { _, err := InstallHooksAdded(); return err }

// InstallHooksAdded is InstallHooks that also names the AIs whose hook is now in place
// ("Claude Code", "Codex", "Antigravity"), so a caller claims only what was added.
func InstallHooksAdded() ([]string, error) { return installHooksAdded(runtime.GOOS) }

func installHooks(goos string) error { _, err := installHooksAdded(goos); return err }

func installHooksAdded(goos string) ([]string, error) {
	var errs []error
	var added []string
	names := map[string]string{"claude-session-start": "Claude Code", "codex-session-start": "Codex"}
	for _, h := range Hooks() {
		if err := h.apply(goos, true); err != nil {
			errs = append(errs, err)
			continue
		}
		added = append(added, names[h.Sub])
	}
	// No Antigravity hook on Windows: Antigravity's hook entry has no shell field, so the
	// PowerShell command Command() builds there isn't verified to run. Windows users still get
	// the Antigravity skill (Skill), and RemoveHooks still removes our group on any OS.
	if HaveAntigravity() && goos != "windows" {
		if err := applyAntigravity(goos, true); err != nil {
			errs = append(errs, err)
		} else {
			added = append(added, "Antigravity")
		}
	}
	return added, errors.Join(errs...)
}

// RemoveHooks removes only our entries (a missing file is fine). Antigravity's file is
// cleaned whenever it exists, even if ~/.gemini/config itself went (a half-removed install).
func RemoveHooks() error {
	var errs []error
	for _, h := range []Hook{{ClaudeSettings(), "claude-session-start"}, {CodexHooks(), "codex-session-start"}} {
		if err := h.apply(runtime.GOOS, false); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if _, err := os.Lstat(AntigravityHooks()); err == nil {
		if err := applyAntigravity(runtime.GOOS, false); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
