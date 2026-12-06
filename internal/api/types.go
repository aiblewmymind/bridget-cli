package api

import (
	"encoding/json"
	"errors"
	"sort"
	"time"
)

// Limits from GET /v1/state.
type Limits struct {
	MaxFileBytes       int64 `json:"max_file_bytes"`
	DocumentMaxBytes   int64 `json:"document_max_bytes"`
	CommitMaxFiles     int   `json:"commit_max_files"`
	CommitMaxBodyBytes int   `json:"commit_max_body_bytes"`
	ReadMaxPaths       int   `json:"read_max_paths"`
	DownloadMaxPaths   int   `json:"download_max_paths"`
}

// DefaultLimits are the contract's defaults, used when a field is missing.
var DefaultLimits = Limits{MaxFileBytes: 1048576, DocumentMaxBytes: 52428800, CommitMaxFiles: 50, CommitMaxBodyBytes: 6291456, ReadMaxPaths: 25, DownloadMaxPaths: 25}

type Head struct {
	Version    *string `json:"version"`
	Generation int64   `json:"generation"`
	Truncated  bool    `json:"truncated"`
}

type FileEntry struct {
	Path    string `json:"path"`
	BlobOID string `json:"blob_oid"`
	Size    int64  `json:"size"`
}

type DocEntry struct {
	Path      string  `json:"path"`
	Version   string  `json:"version"`
	Bytes     int64   `json:"bytes"`
	Mime      string  `json:"mime"`
	SHA256    *string `json:"sha256"`
	UpdatedAt string  `json:"updated_at"`
}

type DeleteGuard struct {
	Limit        int  `json:"limit"`
	Tracked      int  `json:"tracked"`
	AllowDeletes bool `json:"allow_deletes"`
}

type DocumentTypes struct {
	Extensions  []string `json:"extensions"`
	CSVMinBytes int64    `json:"csv_min_bytes"`
}

type StateResp struct {
	SyncID           string         `json:"sync_id"`
	ExpiresAt        string         `json:"expires_at"`
	MinClientVersion string         `json:"min_client_version"`
	Head             Head           `json:"head"`
	Files            []FileEntry    `json:"files"`
	Documents        []DocEntry     `json:"documents"`
	ServerOwned      []string       `json:"server_owned"`
	Excludes         []string       `json:"excludes"`
	Limits           Limits         `json:"limits"`
	DeleteGuard      DeleteGuard    `json:"delete_guard"`
	DocumentTypes    *DocumentTypes `json:"document_types"`
}

type ReadItem struct {
	Path         string  `json:"path"`
	Kind         string  `json:"kind"` // file | missing | unreadable
	Text         *string `json:"text,omitempty"`
	BlobOID      string  `json:"blob_oid,omitempty"`
	LastAuthor   string  `json:"last_author,omitempty"`
	LastCommitAt int64   `json:"last_commit_at,omitempty"`
	Reason       string  `json:"reason,omitempty"`
	Size         int64   `json:"size,omitempty"`
}

type ReadResp struct {
	Version    string     `json:"version"`
	Generation int64      `json:"generation"`
	Items      []ReadItem `json:"items"`
}

// Change is one commit change: Text nil = delete; BaseCommit nil = new file.
type Change struct {
	Path       string  `json:"path"`
	Text       *string `json:"text"`
	BaseCommit *string `json:"base_commit"`
}

type CommitResult struct {
	Path           string  `json:"path"`
	Outcome        string  `json:"outcome"` // saved | merged | deleted | unchanged | conflict | refused
	BlobOID        *string `json:"blob_oid,omitempty"`
	Text           *string `json:"text,omitempty"`
	TextOmitted    bool    `json:"text_omitted,omitempty"`
	Reason         string  `json:"reason,omitempty"`
	Current        *string `json:"current,omitempty"`
	CurrentBlobOID *string `json:"current_blob_oid,omitempty"`
	LastAuthor     *string `json:"last_author,omitempty"`
}

type CommitResp struct {
	Version    *string        `json:"version"`
	Generation int64          `json:"generation"`
	Wrote      bool           `json:"wrote"`
	Results    []CommitResult `json:"results"`
}

type HistoryEntry struct {
	Version string  `json:"version"`
	At      int64   `json:"at"`
	Author  string  `json:"author"`
	Change  string  `json:"change"`
	BlobOID *string `json:"blob_oid"`
	Size    *int64  `json:"size"`
}

type HistoryResp struct {
	Version *string        `json:"version"`
	Entries []HistoryEntry `json:"entries"`
}

type ReadAtResp struct {
	Path    string  `json:"path,omitempty"`
	Kind    string  `json:"kind"` // file | missing | unreadable | invalid
	Text    *string `json:"text,omitempty"`
	BlobOID string  `json:"blob_oid,omitempty"`
	Reason  string  `json:"reason,omitempty"`
	Size    int64   `json:"size,omitempty"`
}

type ReserveResp struct {
	UploadID  string `json:"upload_id"`
	UploadURL string `json:"upload_url"`
	ExpiresAt string `json:"expires_at"`
	// UploadHeaders, when the server sends them, are the headers the presigned PUT was signed
	// with; they go on the PUT exactly as given (R2 refuses a PUT whose signed headers differ).
	UploadHeaders map[string]string `json:"upload_headers,omitempty"`
}

type FinalizeResp struct {
	Outcome        string `json:"outcome"` // saved | conflict | refused | expired | not_uploaded
	Path           string `json:"path,omitempty"`
	Version        string `json:"version,omitempty"`
	CurrentVersion string `json:"current_version,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

type DownloadItem struct {
	Path    string  `json:"path"`
	Version string  `json:"version,omitempty"`
	URL     string  `json:"url,omitempty"`
	Bytes   int64   `json:"bytes,omitempty"`
	SHA256  *string `json:"sha256,omitempty"`
	Missing bool    `json:"missing,omitempty"`
}

type DownloadResp struct {
	Items []DownloadItem `json:"items"`
}

type DocDeleteResp struct {
	Outcome        string `json:"outcome"` // deleted | conflict | not_found
	CurrentVersion string `json:"current_version,omitempty"`
}

type ClaimTaskResp struct {
	Outcome string `json:"outcome"` // claimed | taken | not_a_task | missing
	Version string `json:"version,omitempty"`
	Status  string `json:"status,omitempty"`
	By      string `json:"by,omitempty"`
}

type FolderClaimResp struct {
	Outcome string `json:"outcome"` // claimed | yours
}

// Project is one code project inside the linked folder.
type Project struct {
	Path         string     `json:"path"`
	Address      *string    `json:"address"`
	LastChangeAt *time.Time `json:"last_change_at"`
	LastChange   *string    `json:"last_change"`
}

type ProjectsResp struct {
	Outcome string `json:"outcome"` // changed | unchanged
}

type briefResp struct {
	Text string `json:"text"`
}

// ---------- background app: GET /v1/changes, POST /v1/health ----------

// ChangesResp is GET /v1/changes: the head commit and the documents stamp, nothing else.
type ChangesResp struct {
	HeadVersion        *string `json:"head_version"`
	DocumentsChangedAt *string `json:"documents_changed_at"`
}

// HeldList is deletes_held / documents_held / removals_held: at most 20 paths, the total, and
// the earliest hold's expiry (RFC 3339).
type HeldList struct {
	Paths []string `json:"paths"`
	Total int      `json:"total"`
	Until string   `json:"until"`
}

// SkippedList is icloud_skipped: at most 20 paths and the total.
type SkippedList struct {
	Paths []string `json:"paths"`
	Total int      `json:"total"`
}

type Reason struct {
	Reason string `json:"reason"`
}

type Folders struct {
	Folders []string `json:"folders"`
}

// UpdateFailed is update_failed: an update that was found and not installed. ReasonCode is one
// of the UpdateFailed* codes (the server's copy keys on it); Reason is free text for logs only.
type UpdateFailed struct {
	Version    string `json:"version"`
	ReasonCode string `json:"reason_code"`
	Reason     string `json:"reason,omitempty"`
}

// update_failed reason codes (the server's enum).
const (
	UpdateFailedCrashed   = "crashed_after_update"
	UpdateFailedVerify    = "verify_failed"
	UpdateFailedInstall   = "install_failed"
	UpdateFailedNoRelease = "no_release"
)

// UpdateAvailable is update_available: a newer Bridget (Version, strict semver) exists.
// Required is true when the server refuses this client (426), so syncing has stopped.
type UpdateAvailable struct {
	Version  string `json:"version"`
	Required bool   `json:"required"`
}

// Empty marshals as {} (storage_full).
type Empty struct{}

// Conditions is the health report's conditions object. A nil field is not sent; an empty
// object means ok.
type Conditions struct {
	DeletesHeld      *HeldList     `json:"deletes_held,omitempty"`
	DocumentsHeld    *HeldList     `json:"documents_held,omitempty"`
	RemovalsHeld     *HeldList     `json:"removals_held,omitempty"`
	SyncPaused       *Reason       `json:"sync_paused,omitempty"`       // recovery
	FolderMissing    *Reason       `json:"folder_missing,omitempty"`    // missing | unreadable | emptied | mismatch | offline
	PermissionNeeded *Folders      `json:"permission_needed,omitempty"` // at most 5 folders
	StorageFull      *Empty        `json:"storage_full,omitempty"`
	UpdateFailed     *UpdateFailed `json:"update_failed,omitempty"`
	IcloudSkipped    *SkippedList  `json:"icloud_skipped,omitempty"`
	// UpdateAvailable is append-only like every condition: /v1/health is exempt from the
	// version gate, so a released helper's body must stay acceptable.
	UpdateAvailable *UpdateAvailable `json:"update_available,omitempty"`
}

func (h HeldList) MarshalJSON() ([]byte, error) {
	type plain HeldList
	if h.Paths == nil {
		h.Paths = []string{}
	}
	return json.Marshal(plain(h))
}

func (s SkippedList) MarshalJSON() ([]byte, error) {
	type plain SkippedList
	if s.Paths == nil {
		s.Paths = []string{}
	}
	return json.Marshal(plain(s))
}

func (f Folders) MarshalJSON() ([]byte, error) {
	type plain Folders
	if f.Folders == nil {
		f.Folders = []string{}
	}
	return json.Marshal(plain(f))
}

// HealthBody is one POST /v1/health: exactly one of Unlinked, AgentOff or Conditions (nil
// Conditions with neither flag sends an empty object: ok).
type HealthBody struct {
	Unlinked   bool
	AgentOff   bool
	Conditions *Conditions
}

// ErrHealthBody: a body with more than one kind set (never sent).
var ErrHealthBody = errors.New("health: exactly one of unlinked, agent off or conditions")

const (
	maxConditionPaths = 20
	maxPathChars      = 1024
	maxFolders        = 5
)

// TrimConditions fits a conditions object to the server's limits (Global Constraints "Health
// detail size"): at most 20 paths per list (5 folders), no path over 1024 characters, then the
// longest paths dropped first until the JSON is at most maxBytes. Totals are kept.
func TrimConditions(c *Conditions, maxBytes int) {
	if c == nil {
		return
	}
	var lists []*[]string
	for _, h := range []*HeldList{c.DeletesHeld, c.DocumentsHeld, c.RemovalsHeld} {
		if h != nil {
			lists = append(lists, &h.Paths)
		}
	}
	if c.IcloudSkipped != nil {
		lists = append(lists, &c.IcloudSkipped.Paths)
	}
	for _, l := range lists {
		*l = capPaths(*l, maxConditionPaths)
	}
	if c.PermissionNeeded != nil {
		c.PermissionNeeded.Folders = capPaths(c.PermissionNeeded.Folders, maxFolders)
	}
	size := func() int { b, _ := json.Marshal(c); return len(b) }
	for size() > maxBytes {
		var li, pi, best = -1, -1, -1
		for i, l := range lists {
			for j, p := range *l {
				if len(p) > best {
					li, pi, best = i, j, len(p)
				}
			}
		}
		if li < 0 {
			return
		}
		l := lists[li]
		*l = append((*l)[:pi:pi], (*l)[pi+1:]...)
	}
}

// capPaths drops over-long paths and keeps the first n in sorted order.
func capPaths(ps []string, n int) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		if utf16Len(p) <= maxPathChars {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// utf16Len is the length the server's schema measures (JavaScript string length).
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}
