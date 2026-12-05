package install

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"

	"github.com/aiblewmymind/bridget-cli/internal/paths"
)

// Antigravity (CLI and App) keeps user-level hooks in ~/.gemini/config/hooks.json, in a flat
// shape unlike Claude's and Codex's: named groups, each mapping an event to an array of
// handlers, with no matcher and no nested "hooks" array:
//
//	{ "<group>": { "<Event>": [ { "type": "command", "command": "...", "timeout": <seconds> } ] } }
//
// Ours is the group named "bridget"; the group name is the ownership marker.
const antigravityGroup = "bridget"

// AntigravityDir is ~/.gemini/config, the folder Antigravity's CLI and App share.
func AntigravityDir() string { return filepath.Join(paths.Home(), ".gemini", "config") }

// AntigravityHooks is ~/.gemini/config/hooks.json.
func AntigravityHooks() string { return filepath.Join(AntigravityDir(), "hooks.json") }

// AntigravitySkillDir is where Bridget's skill goes for Antigravity.
func AntigravitySkillDir() string { return filepath.Join(AntigravityDir(), "skills", "bridget") }

// HaveAntigravity: ~/.gemini/config is a directory (Antigravity is installed).
func HaveAntigravity() bool {
	fi, err := os.Stat(AntigravityDir())
	return err == nil && fi.IsDir()
}

// antigravityGroupNode is our group: {"SessionStart": [{"type","command","timeout"}]}. The
// handler has no shell field (Antigravity documents none), so only the command is kept.
func antigravityGroupNode(goos string) *node {
	_, command := Command("antigravity-session-start", goos)
	h := obj()
	h.set("type", scalar("command"))
	h.set("command", scalar(command))
	h.set("timeout", scalar(20))
	g := obj()
	g.set("SessionStart", &node{kind: 'a', items: []*node{h}})
	return g
}

// shapeOKAntigravity checks the flat shape: an object of groups, each an object of events,
// each an array of handler objects. Anything else is left untouched.
func shapeOKAntigravity(root *node) bool {
	if root.kind != 'o' {
		return false
	}
	for _, g := range root.vals {
		if g.kind != 'o' {
			return false
		}
		for _, ev := range g.vals {
			if ev.kind != 'a' {
				return false
			}
			for _, h := range ev.items {
				if h.kind != 'o' {
					return false
				}
			}
		}
	}
	return true
}

// mergeAntigravity returns the new hooks.json: our group replaced in place (or appended) when
// add, removed otherwise. Other groups, key order and indentation are kept.
func mergeAntigravity(content []byte, goos string, add bool) ([]byte, bool, error) {
	root := obj()
	indent := "  "
	if len(bytes.TrimSpace(content)) != 0 {
		var err error
		root, err = parseJSON(content)
		if err != nil || !shapeOKAntigravity(root) {
			return nil, false, ErrUnparseable
		}
		indent = detectIndent(content)
	}
	if add {
		root.set(antigravityGroup, antigravityGroupNode(goos))
		return root.encode(indent), true, nil
	}
	if _, ok := root.vals[antigravityGroup]; !ok {
		return content, false, nil
	}
	root.del(antigravityGroup)
	return root.encode(indent), true, nil
}

// manualLineAntigravity is the flat snippet to add by hand: "bridget": {"SessionStart": [...]}.
func manualLineAntigravity(goos string) string {
	k, _ := marshalNoEscape(antigravityGroup)
	return string(k) + ": " + string(bytes.TrimSpace(antigravityGroupNode(goos).encode("")))
}

// applyAntigravity installs (add) or removes our group in ~/.gemini/config/hooks.json.
// A file left untouched says where the snippet goes, since the flat shape has no "hooks" key.
func applyAntigravity(goos string, add bool) error {
	err := apply(AntigravityHooks(), add,
		func(c []byte, add bool) ([]byte, bool, error) { return mergeAntigravity(c, goos, add) },
		func() string { return manualLineAntigravity(goos) })
	var me *ManualEdit
	if errors.As(err, &me) {
		me.Hint = antigravityManualHint
	}
	return err
}

const antigravityManualHint = "at the top level of hooks.json, next to any existing groups"
