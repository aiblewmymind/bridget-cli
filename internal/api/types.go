package api

import "time"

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
