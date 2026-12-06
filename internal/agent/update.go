package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/fsutil"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
	"github.com/aiblewmymind/bridget-cli/internal/release"
	"github.com/aiblewmymind/bridget-cli/internal/verifyver"
)

const (
	// CrashStarts starts of a freshly installed version within CrashWindow of its update,
	// with no successful pass in between, roll it back.
	CrashStarts = 3
	CrashWindow = 10 * time.Minute
	// CrashReason is the update_failed reason a rollback reports.
	CrashReason = "crashed after update"
)

// UpdateRecord is paths.Root()/agent-update.json: the version the last self-update installed,
// when, the background app's starts since then (a successful pass clears them), and the
// version a rollback refused, which is never installed again.
type UpdateRecord struct {
	Version    string      `json:"version,omitempty"`
	Updated    time.Time   `json:"updated,omitempty"`
	Started    []time.Time `json:"started,omitempty"`
	BadVersion string      `json:"badVersion,omitempty"`
}

// UpdateRecordPath is ~/.amplifiers/agent-update.json.
func UpdateRecordPath() string { return filepath.Join(paths.Root(), "agent-update.json") }

// LoadUpdateRecord reads the record; a missing file is an empty record.
func LoadUpdateRecord() (UpdateRecord, error) {
	var r UpdateRecord
	b, err := os.ReadFile(UpdateRecordPath())
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return UpdateRecord{}, fmt.Errorf("agent-update.json unreadable: %w", err)
	}
	return r, nil
}

// SaveUpdateRecord writes the record atomically.
func SaveUpdateRecord(r UpdateRecord) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(paths.Root(), 0o700); err != nil {
		return err
	}
	return fsutil.WriteAtomic(UpdateRecordPath(), b, 0o600)
}

// Releaser is the part of release.Client the updater uses (tests stub it).
type Releaser interface {
	Latest(ctx context.Context, base string) (string, error)
	// Apply fetches, verifies, checks `<staged> version`, keeps bridget.prev and installs.
	Apply(ctx context.Context, server, base, version, env, installed string) error
}

// Updater is the background app's self-update and its crash-loop rollback.
type Updater struct {
	Release Releaser
	// Config reads the linked config (the release channel). Nil: config.Load.
	Config func() (config.Config, error)
	// Current is this binary's version; Installed is the version passed to the verifier's
	// --after ("" for a dev build).
	Current   string
	Installed string
	Now       func() time.Time
	// Restore puts bridget.prev back (release.RestorePrevious).
	Restore func() error
	// Running reports whether this process runs the installed binary. An update replaces
	// only that binary, so from anywhere else the restart would start the old one again.
	// Nil: always.
	Running func() bool
	// AfterInstall runs after a successful install (the same follow-up `bridget update` does).
	AfterInstall func(cfg config.Config)

	passCleared bool // the start list is known empty for the rest of this process
}

func (u *Updater) now() time.Time {
	if u.Now != nil {
		return u.Now()
	}
	return time.Now()
}

// UpdateCheck is what the release channel says (Updater.Check).
type UpdateCheck struct {
	// Latest is the channel's newest version; Newer reports it is newer than this binary.
	Latest string
	Newer  bool
	// BadVersion is the version a rollback refused ("" none). It is filled even when the
	// channel couldn't be read.
	BadVersion string
}

// Refused reports that Latest is newer than this binary but not newer than the version a
// rollback refused, so it is never installed (Review Focus 5).
func (c UpdateCheck) Refused() bool {
	return c.Newer && c.BadVersion != "" && !verifyver.Newer(c.Latest, c.BadVersion)
}

func (u *Updater) config() (config.Config, error) {
	load := u.Config
	if load == nil {
		load = config.Load
	}
	cfg, err := load()
	if err != nil {
		return cfg, err
	}
	if cfg.Releases == "" || cfg.Env == "" {
		return cfg, errors.New("this computer doesn't know where Bridget releases are")
	}
	return cfg, nil
}

// Check reads the release channel (Deps.CheckUpdate). An unreadable update record is an error
// (never risk reinstalling a version we can no longer see was bad); an unreachable channel
// returns the record's BadVersion with the error.
func (u *Updater) Check(ctx context.Context) (UpdateCheck, error) {
	var c UpdateCheck
	rec, err := LoadUpdateRecord()
	if err != nil {
		return c, err
	}
	c.BadVersion = rec.BadVersion
	cfg, err := u.config()
	if err != nil {
		return c, err
	}
	latest, err := u.Release.Latest(ctx, cfg.Releases)
	if err != nil {
		return c, err
	}
	c.Latest, c.Newer = latest, verifyver.Newer(latest, u.Current)
	return c, nil
}

// Install installs version through the shared path (Deps.InstallUpdate; only when the user
// chose automatic updates). updated=true means the new binary is in place and the process
// must exit ExitRestart. An *UpdateFailure is an update that was refused or failed to
// install; any other error (offline, the apply lock held, not the installed binary) is only
// logged by the loop.
func (u *Updater) Install(ctx context.Context, version string) (bool, error) {
	cfg, err := u.config()
	if err != nil {
		return false, err
	}
	rec, err := LoadUpdateRecord()
	if err != nil {
		return false, err
	}
	if rec.BadVersion != "" && !verifyver.Newer(version, rec.BadVersion) {
		return false, &UpdateFailure{Version: rec.BadVersion, Code: api.UpdateFailedCrashed, Reason: CrashReason}
	}
	if u.Running != nil && !u.Running() {
		return false, errors.New("not running the installed Bridget, so not updating it")
	}
	if err := u.Release.Apply(ctx, cfg.Server, cfg.Releases, version, cfg.Env, u.Installed); err != nil {
		if errors.Is(err, release.ErrCheck) || errors.Is(err, release.ErrBusy) || ctx.Err() != nil {
			return false, err
		}
		return false, &UpdateFailure{Version: version, Code: FailureCode(err), Reason: err.Error()}
	}
	rec.Version, rec.Updated, rec.Started = version, u.now().UTC(), nil
	if err := SaveUpdateRecord(rec); err != nil {
		// The update stands; only the crash-loop guard is lost for it.
		return true, fmt.Errorf("updated, but couldn't record it: %w", err)
	}
	if u.AfterInstall != nil {
		u.AfterInstall(cfg)
	}
	return true, nil
}

// FailureCode is the update_failed reason code for an Apply error: a failed signature or
// signed-version check is verify_failed; anything after it (the staged run, keeping
// bridget.prev, the swap) is install_failed.
func FailureCode(err error) string {
	var v *release.VerifyError
	if errors.As(err, &v) {
		return api.UpdateFailedVerify
	}
	return api.UpdateFailedInstall
}

// RecordStart records a start of the background app (call it first thing in `agent run`).
// The third start of a freshly installed version within CrashWindow of its update, with no
// successful pass in between, restores bridget.prev, records the version as bad and returns
// it: the caller reports update_failed{version, CrashReason} and exits ExitRestart, so the
// restored binary starts.
func (u *Updater) RecordStart() (rolledBack string, err error) {
	rec, err := LoadUpdateRecord()
	if err != nil {
		return "", err
	}
	now := u.now().UTC()
	if rec.Version == "" {
		return "", nil
	}
	if rec.Version != u.Current || now.Sub(rec.Updated) > CrashWindow || now.Before(rec.Updated) {
		// Not the freshly installed binary, or past its window: the update is settled.
		rec.Version, rec.Updated, rec.Started = "", time.Time{}, nil
		return "", SaveUpdateRecord(rec)
	}
	rec.Started = append(rec.Started, now)
	if len(rec.Started) < CrashStarts {
		return "", SaveUpdateRecord(rec)
	}
	if err := u.Restore(); err != nil {
		_ = SaveUpdateRecord(rec)
		return "", fmt.Errorf("Bridget %s keeps stopping, but couldn't go back to the previous version: %w", rec.Version, err)
	}
	bad := rec.Version
	rec.BadVersion, rec.Version, rec.Updated, rec.Started = bad, "", time.Time{}, nil
	if err := SaveUpdateRecord(rec); err != nil {
		return bad, fmt.Errorf("went back from %s, but couldn't record it: %w", bad, err)
	}
	return bad, nil
}

// PassOK clears the start list after a successful pass (Deps.PassOK): the new version works.
func (u *Updater) PassOK() {
	if u.passCleared {
		return
	}
	rec, err := LoadUpdateRecord()
	if err != nil {
		return
	}
	if len(rec.Started) > 0 {
		rec.Started = nil
		if SaveUpdateRecord(rec) != nil {
			return
		}
	}
	u.passCleared = true
}

// ExeWatch reports whether the executable at path was replaced since the watch began (a manual
// `bridget update` swapped it, and its restart of the background app may have failed, A6): a
// different file, size or modification time. A missing or unreadable file is no change; a swap
// in progress is seen on the next check. The loop then exits ExitRestart and the OS starts the
// new binary. A SIGTERM mid-pass (the OS stopping the old process) has the same exposure as a
// crash, which a pass already survives.
func ExeWatch(path string) func() bool {
	start, err := os.Stat(path)
	if err != nil {
		return func() bool { return false }
	}
	return func() bool {
		fi, err := os.Stat(path)
		if err != nil {
			return false
		}
		return !os.SameFile(start, fi) || fi.Size() != start.Size() || !fi.ModTime().Equal(start.ModTime())
	}
}
