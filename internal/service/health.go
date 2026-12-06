package service

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/fsutil"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
)

// LastHealth is the most recent health this computer reported to the server, kept so `bridget
// agent status` can show it. Status is one of the server's last_status names (ok,
// sync_paused, …, agent_off); it is never shown as is (StatusWords).
type LastHealth struct {
	At     time.Time `json:"at"`
	Status string    `json:"status"`
	Sent   bool      `json:"sent"` // the server accepted it
}

// LastHealthPath is ~/.amplifiers/agent-health.json.
func LastHealthPath() string { return filepath.Join(paths.Root(), "agent-health.json") }

// SaveLastHealth records h (best effort for callers).
func SaveLastHealth(h LastHealth) error {
	b, err := json.Marshal(h)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(paths.Root(), 0o700); err != nil {
		return err
	}
	return fsutil.WriteAtomic(LastHealthPath(), append(b, '\n'), 0o600)
}

// LoadLastHealth reads the record; ok is false when there is none.
func LoadLastHealth() (LastHealth, bool) {
	b, err := os.ReadFile(LastHealthPath())
	if err != nil {
		return LastHealth{}, false
	}
	var h LastHealth
	if json.Unmarshal(b, &h) != nil || h.Status == "" {
		return LastHealth{}, false
	}
	return h, true
}

var statusWords = map[string]string{
	"ok":                "in sync",
	"sync_paused":       "sync is paused until you confirm a change",
	"folder_missing":    "the folder can't be found",
	"permission_needed": "it needs permission to read the folder",
	"storage_full":      "your shared context is full",
	"deletes_held":      "some deleted files are waiting for a yes before they're removed from your shared context",
	"documents_held":    "some deleted documents are waiting for a yes before they're removed from your shared context",
	"removals_held":     "some files removed from your shared context are waiting before they're removed here",
	"update_available":  "a Bridget update is ready; run `bridget update`",
	"update_failed":     "an update didn't install",
	"icloud_skipped":    "some files that are only in iCloud were skipped",
	"unlinked":          "the folder was unlinked",
	"agent_off":         "the background app is off",
}

// StatusWords is a health status in plain words for the user.
func StatusWords(status string) string {
	if w, ok := statusWords[status]; ok {
		return w
	}
	return "something needs attention"
}
