// Package config is ~/.amplifiers/config.json: which folder this computer links, and where.
package config

import (
	"encoding/json"
	"errors"
	"os"

	"github.com/aiblewmymind/bridget-cli/internal/fsutil"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
)

// ErrNotLinked means there is no config.json (exit 8).
var ErrNotLinked = errors.New("not linked")

// MinTrashKeepDays is the floor for safety-copy retention.
const MinTrashKeepDays = 30

type Config struct {
	Schema          int    `json:"schema"`
	Server          string `json:"server"`
	ContextHost     string `json:"context_host"`
	Folder          string `json:"folder"`
	FolderID        string `json:"folder_id"`
	WorkspaceID     string `json:"workspace_id,omitempty"`
	Label           string `json:"label,omitempty"`
	Releases        string `json:"releases,omitempty"`
	Env             string `json:"env,omitempty"`
	TrashKeepDays   int    `json:"trash_keep_days,omitempty"`
	LastUpdateCheck int64  `json:"last_update_check,omitempty"`
	UpdateAvailable string `json:"update_available,omitempty"`
	// ExtraSkillDirs are skills folders (canonical) added by `bridget skill install --dir`.
	ExtraSkillDirs []string `json:"extra_skill_dirs,omitempty"`
	// AntigravitySkillOffered: the Antigravity skill was installed once (by link or by the
	// first sync that saw ~/.gemini/config); it is never installed again automatically.
	AntigravitySkillOffered bool `json:"antigravity_skill_offered,omitempty"`
	// Agent is the user's answer about the background app: "on" (installed), "off" (they said
	// not now, or this computer can't run it; the server holds agent_off), "" (never asked).
	Agent string `json:"agent,omitempty"`
	// AutoUpdate: the user chose automatic updates for the background app (`bridget agent
	// auto-update on`, or --auto-update at link or agent install). Off (the default), the app
	// never installs anything itself: it reports update_available and the user's AI asks.
	AutoUpdate bool `json:"auto_update,omitempty"`
}

// Agent values.
const (
	AgentOn  = "on"
	AgentOff = "off"
)

// KeepDays applies the default and the 30-day floor.
func (c Config) KeepDays() int {
	if c.TrashKeepDays < MinTrashKeepDays {
		return MinTrashKeepDays
	}
	return c.TrashKeepDays
}

// Load reads config.json; missing → ErrNotLinked.
func Load() (Config, error) {
	b, err := os.ReadFile(paths.Config())
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, ErrNotLinked
	}
	if err != nil {
		return Config{}, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return Config{}, err
	}
	if c.TrashKeepDays == 0 {
		c.TrashKeepDays = MinTrashKeepDays
	}
	return c, nil
}

// Save writes config.json atomically.
func Save(c Config) error {
	if c.Schema == 0 {
		c.Schema = 1
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(paths.Config(), append(b, '\n'), 0o600)
}

// Remove deletes config.json (missing is fine).
func Remove() error {
	err := os.Remove(paths.Config())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
