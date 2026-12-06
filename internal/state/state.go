// Package state is ~/.amplifiers/folders/<folder_id>/state.json: per path, the version this
// computer last synced (its base). Schema 1.
package state

import (
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/fsutil"
	"github.com/aiblewmymind/bridget-cli/internal/version"
)

// ErrNewerSchema means the file was written by a newer program (exit 7).
var ErrNewerSchema = errors.New("state written by a newer Bridget")

type Source string

const (
	SourceGit Source = "git"
	SourceDoc Source = "doc"
)

// Conflict records a conflict copy beside the original.
type Conflict struct {
	CopyPath         string `json:"copy_path"`
	ServerBase       string `json:"server_base"`
	ServerBaseCommit string `json:"server_base_commit"`
	CopyHash         string `json:"copy_hash"`
	// Guarded: the copy holds this computer's text after a task-status refusal; the original
	// already holds the server version and syncs normally. The copy is never refreshed or
	// removed by sync; the flag clears when the user deletes the copy.
	Guarded bool `json:"guarded,omitempty"`
}

// Unsynced marks a file the server refused to store (name or server-side kind); it is kept
// local and not re-sent until LocalHash changes.
type Unsynced struct {
	Reason    string `json:"reason"` // "name_refused" | "server_not_text"
	LocalHash string `json:"local_hash"`
}

type Entry struct {
	Unsynced   *Unsynced `json:"unsynced,omitempty"`
	Source     Source    `json:"source"`
	Base       string    `json:"base"`                  // git blob oid, or document version "d<n>"
	BaseCommit string    `json:"base_commit,omitempty"` // head version at which Base was seen (git only)
	LocalHash  string    `json:"local_hash"`            // blob oid (git) or sha256 (doc) of the local bytes when last synced
	NormHash   string    `json:"norm_hash,omitempty"`   // sha256 of the text with CRLF→LF (git only)
	EOL        string    `json:"eol,omitempty"`         // the base's line-ending style
	Size       int64     `json:"size"`
	MtimeNs    int64     `json:"mtime_ns"`
	Conflict   *Conflict `json:"conflict,omitempty"`
}

// Hold directions.
const (
	HoldToServer = "to_server" // missing from the folder, still in Bridget: the server delete waits
	HoldToLocal  = "to_local"  // removed in Bridget by a mass delete, still in the folder: the local delete waits
)

// Hold is a delete a background pass took out of its plan instead of asking.
type Hold struct {
	Path string `json:"path"`
	Dir  string `json:"dir"`           // HoldToServer | HoldToLocal
	Doc  bool   `json:"doc,omitempty"` // a document (to_server: reported as documents_held)
	// Budget: a text delete held only because the 24 h budget ran out; released once the
	// window has room again (guard and document holds are not).
	Budget bool      `json:"budget,omitempty"`
	Since  time.Time `json:"since"`
}

type State struct {
	Schema         int              `json:"schema"`
	FolderID       string           `json:"folder_id"`
	HeadVersion    string           `json:"head_version,omitempty"`
	HeadGeneration int64            `json:"head_generation"`
	Recovery       bool             `json:"recovery"`
	ProjectsSent   string           `json:"projects_sent,omitempty"`
	Held           []string         `json:"held,omitempty"`
	Files          map[string]Entry `json:"files"`

	// Background app. Only background passes write these, except that a
	// foreground --allow-deletes pass drops the holds it resolves.
	BgHolds []Hold `json:"bg_holds,omitempty"`
	// BgExpired: to_local holds that expired; their local deletes are applied without being
	// held again or counted toward local_mass_delete. An entry goes once applied or moot.
	BgExpired []string `json:"bg_expired,omitempty"`
	// StorageFullAt: when a document upload was last refused for the workspace cap; document
	// uploads wait 24 h from here.
	StorageFullAt time.Time `json:"storage_full_at,omitzero"`
	// BgDeletes: the server deletes background passes made in the last 24 h (the rolling budget).
	BgDeletes []time.Time `json:"bg_deletes,omitempty"`
	// DocumentsChangedAt: the /v1/changes documents stamp as of the last sync.
	DocumentsChangedAt string `json:"documents_changed_at,omitempty"`
	// Excludes: the server's excludes from the last /state, for the background app's local scan.
	Excludes []string `json:"excludes,omitempty"`
}

// New is the state of a never-synced folder: a recovery pass.
func New(folderID string) State {
	return State{Schema: version.StateSchema, FolderID: folderID, Recovery: true, Files: map[string]Entry{}}
}

// Load reads the state; missing → a recovery state; a newer schema → ErrNewerSchema.
func Load(path string) (State, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return New(""), nil
	}
	if err != nil {
		return State{}, err
	}
	var s State
	if err := json.Unmarshal(b, &s); err != nil {
		// An unreadable state is treated like a lost one: recovery, never a guess.
		return New(""), nil
	}
	if s.Schema > version.StateSchema {
		return State{}, ErrNewerSchema
	}
	if s.Schema < version.StateSchema {
		s.Schema = version.StateSchema // no older schema exists yet; migrate forward here
	}
	if s.Files == nil {
		s.Files = map[string]Entry{}
	}
	return s, nil
}

// Save writes the state atomically.
func Save(path string, s State) error {
	if s.Schema == 0 {
		s.Schema = version.StateSchema
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, b, 0o600)
}
