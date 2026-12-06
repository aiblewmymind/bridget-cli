// Package agent is the background app's loop: every
// minute a local change check and a remote change check, a pass when either shows a change,
// a full pass hourly and on wake, a health report after every pass, and an update check every UpdateEvery:
// it installs the update only when the user chose automatic updates (config.AutoUpdate), and
// otherwise reports update_available so the user's AI can ask first.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"regexp"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/lock"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
	"github.com/aiblewmymind/bridget-cli/internal/scan"
	"github.com/aiblewmymind/bridget-cli/internal/service"
	"github.com/aiblewmymind/bridget-cli/internal/state"
	bsync "github.com/aiblewmymind/bridget-cli/internal/sync"
)

const (
	Tick         = 60 * time.Second
	FullEvery    = time.Hour
	MaxBackoff   = 15 * time.Minute
	ProbeTimeout = 30 * time.Second
	// WakeJump: a wall-clock gap between ticks larger than this is a wake from sleep.
	WakeJump = 2 * Tick
	// UpdateEvery: how often the self-update check runs (and at once on a 426). Every 5 minutes
	// until Bridget has a stable release, so a hot fix reaches computers with automatic updates
	// within minutes; one small read of the channel's latest.json each time.
	// Back to daily (24 h) at the first stable release.
	UpdateEvery = 5 * time.Minute
	// InstallRetryEvery: a version whose automatic install failed is tried again only after this
	// long, so a failing install doesn't download the program every UpdateEvery. A newer version
	// (a hot fix) installs at the next check.
	InstallRetryEvery = 24 * time.Hour
	// RequiredHold: after a 426 the loop makes no change checks or passes for this long (it asks
	// the server again after it); the update check keeps running every UpdateEvery meanwhile, so
	// a required version installs as soon as it is released (with automatic updates).
	RequiredHold = 24 * time.Hour
	// HealthMaxBytes is the server's limit on JSON.stringify(conditions) (Global Constraints
	// "Health detail size").
	HealthMaxBytes = 12000
	// LockWait: a pass waits this long for the sync lock, then skips the tick.
	LockWait = 2 * time.Second
	// ExitRestart is the process exit code that means "start me again".
	// Exit 0 means "stay stopped".
	ExitRestart = 75
)

// ErrRestart: Run wants the process to exit with ExitRestart (a self-update installed a new
// binary). Run returns nil for "stay stopped" (signed out, claim held, not linked), after
// removing the OS registration.
var ErrRestart = errors.New("the background app restarts")

// UpdateFailure is the error InstallUpdate returns when an update was found but not installed
// (a refused bad version, verification, the staged version check, the swap). The loop reports
// it as update_failed{version, reason_code: Code}; any other error (offline, no release
// channel, the apply lock held) is only logged.
type UpdateFailure struct {
	Version string
	Code    string // an api.UpdateFailed* reason code
	Reason  string // free text, for logs
}

func (e *UpdateFailure) Error() string { return "update to " + e.Version + " failed: " + e.Reason }

// Deps is everything the loop touches, injectable for tests. Nil fields get the production
// implementation (Changes, Pass and Health have none: the caller builds the client).
type Deps struct {
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
	// After is the probe's timeout timer.
	After func(d time.Duration) <-chan time.Time

	LoadConfig func() (config.Config, error)
	LoadState  func(folderID string) (state.State, error)
	// StoreDocumentsChangedAt records the /v1/changes documents stamp in the state after a
	// pass (the pass doesn't set it), under the sync lock.
	StoreDocumentsChangedAt func(ctx context.Context, folderID, stamp string) error

	Changes func(ctx context.Context, folderID string) (api.ChangesResp, error)
	// Pass runs one background pass (sync.Options{Background: true, LockWait: LockWait}).
	Pass   func(ctx context.Context) (bsync.Report, error)
	Health func(ctx context.Context, folderID string, body api.HealthBody) error
	// SaveLastHealth keeps the last report for `bridget agent status`.
	SaveLastHealth func(service.LastHealth) error
	// CheckUpdate reads the release channel (Updater.Check), every UpdateEvery and on a 426.
	CheckUpdate func(ctx context.Context) (UpdateCheck, error)
	// InstallUpdate installs version, only when config.AutoUpdate is on; updated=true means
	// the loop exits with ExitRestart (Updater.Install).
	InstallUpdate func(ctx context.Context, version string) (updated bool, err error)
	// ExeChanged reports that the executable on disk is no longer the one running (a manual
	// `bridget update` swapped it); checked hourly, it makes the loop exit ExitRestart.
	ExeChanged func() bool
	// PassOK runs after every pass that completed: it clears the crash-loop start list
	// (Updater.PassOK).
	PassOK func()
	// Uninstall removes the OS registration before an exit 0. On Windows the
	// task's repetition would otherwise start it again.
	Uninstall func() error

	Snapshot SnapshotFunc
	// Protected names the privacy-protected folders root is in (macOS only).
	Protected func(root string) []string
	// ReadDir is the permission probe's read of the root.
	ReadDir func(root string) error

	Log *Log
}

func (d *Deps) defaults() {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Sleep == nil {
		d.Sleep = sleepCtx
	}
	if d.After == nil {
		d.After = time.After
	}
	if d.LoadConfig == nil {
		d.LoadConfig = config.Load
	}
	if d.LoadState == nil {
		d.LoadState = func(id string) (state.State, error) { return state.Load(paths.FolderState(id)) }
	}
	if d.StoreDocumentsChangedAt == nil {
		d.StoreDocumentsChangedAt = StoreDocumentsChangedAt
	}
	if d.SaveLastHealth == nil {
		d.SaveLastHealth = service.SaveLastHealth
	}
	if d.CheckUpdate == nil {
		d.CheckUpdate = func(context.Context) (UpdateCheck, error) { return UpdateCheck{}, nil }
	}
	if d.InstallUpdate == nil {
		d.InstallUpdate = func(context.Context, string) (bool, error) {
			return false, errors.New("no updater")
		}
	}
	if d.ExeChanged == nil {
		d.ExeChanged = func() bool { return false }
		if p, err := service.Exe(); err == nil {
			d.ExeChanged = ExeWatch(p)
		}
	}
	if d.PassOK == nil {
		d.PassOK = func() {}
	}
	if d.Uninstall == nil {
		d.Uninstall = service.Uninstall
	}
	if d.Snapshot == nil {
		d.Snapshot = scan.Stats
	}
	if d.Protected == nil {
		d.Protected = protectedFolders
	}
	if d.ReadDir == nil {
		d.ReadDir = readOne
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// readOne lists one entry of root: enough to meet a privacy prompt or EPERM.
func readOne(root string) error {
	f, err := os.Open(root)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Readdirnames(1)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// StoreDocumentsChangedAt writes the documents stamp into the folder's state under the sync
// lock, so it never races a hook pass. A folder with no state yet is left alone.
func StoreDocumentsChangedAt(ctx context.Context, folderID, stamp string) error {
	release, err := lock.Acquire(ctx, LockWait)
	if err != nil {
		return err
	}
	defer release()
	p := paths.FolderState(folderID)
	st, err := state.Load(p)
	if err != nil || st.FolderID == "" || st.DocumentsChangedAt == stamp {
		return err
	}
	st.DocumentsChangedAt = stamp
	return state.Save(p, st)
}

// errStop ends Run with nil (exit 0, stay stopped).
var errStop = errors.New("stop")

type remoteKey struct{ head, docs string }

func keyOf(c api.ChangesResp) remoteKey {
	var k remoteKey
	if c.HeadVersion != nil {
		k.head = *c.HeadVersion
	}
	if c.DocumentsChangedAt != nil {
		k.docs = *c.DocumentsChangedAt
	}
	return k
}

type loop struct {
	d   Deps
	det *Detector

	lastTick     time.Time // wall clock (no monotonic reading) when the last sleep began
	lastPass     time.Time
	lastUpdate   time.Time
	loggedLatest string    // the latest version the log last reported, so a check is logged only when it changes
	updateTick   bool      // the update check already ran this tick
	lastExeCheck time.Time // the hourly swapped-executable check
	backoffUntil time.Time // 5xx, 429, offline (cleared on wake)
	holdUntil    time.Time // 403 disabled (an hour), 426 (until the next update check)
	chFails      int       // consecutive change-check failures
	passFails    int       // consecutive pass failures
	readOnly     bool      // 403 pro_required: passes run hourly, read-only
	forcePass    bool

	// Updates. check is the last successful channel read (nil: none yet); badVersion the
	// version a rollback refused; installFailed the last automatic install's failure.
	// updateMode: the server answered 426 (minVersion) and no update installed; health then
	// goes out hourly with only the update conditions, and nothing else is called.
	check         *UpdateCheck
	badVersion    string
	installFailed *api.UpdateFailed
	installTried  time.Time // when the failed install in installFailed was tried
	updateMode    bool
	minVersion    string
	lastReport    time.Time // the last health post attempted

	remoteBase *remoteKey // the remote values the last completed pass started from

	probing  chan error // a permission probe still blocked (never more than one)
	permNeed []string   // folders reported as permission_needed

	healthRetry bool      // the last report wasn't delivered (5xx, offline): send it again
	healthFails int       // consecutive undelivered reports (backoff)
	healthUntil time.Time // the next retry of an undelivered report; its own clock, so a health outage never delays passes or change checks

	lastConds  *api.Conditions // the last completed pass's conditions
	lastPosted string
}

// Run is the background app's loop. It returns nil for "stay stopped" (after Uninstall),
// ErrRestart for "start me again", or the context's error when it is cancelled.
func Run(ctx context.Context, d Deps) error {
	d.defaults()
	l := &loop{d: d, det: NewDetector(d.Snapshot)}
	l.logf("started")
	for {
		err := l.tick(ctx)
		if errors.Is(err, errStop) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		l.lastTick = l.d.Now().Round(0)
		if err := l.d.Sleep(ctx, Tick); err != nil {
			return err
		}
	}
}

func (l *loop) logf(format string, a ...any) { l.d.Log.Printf(format, a...) }

func (l *loop) tick(ctx context.Context) error {
	// Round(0) strips the monotonic reading: on macOS the monotonic clock stops during sleep,
	// so only the wall clock shows the jump.
	now := l.d.Now().Round(0)
	l.updateTick = false
	wake := !l.lastTick.IsZero() && now.Sub(l.lastTick) > WakeJump
	if wake {
		l.logf("woke after %s", now.Sub(l.lastTick).Round(time.Second))
		l.backoffUntil, l.healthUntil = time.Time{}, time.Time{}
	}
	if l.lastExeCheck.IsZero() {
		l.lastExeCheck = now
	} else if now.Sub(l.lastExeCheck) >= FullEvery {
		l.lastExeCheck = now
		if l.d.ExeChanged() {
			l.logf("Bridget was updated on disk; restarting")
			return ErrRestart
		}
	}
	cfg, err := l.d.LoadConfig()
	if errors.Is(err, config.ErrNotLinked) {
		return l.stop("this computer is no longer linked")
	}
	if err != nil {
		l.logf("couldn't read the config: %v", err)
		return nil
	}
	if l.lastUpdate.IsZero() || now.Sub(l.lastUpdate) >= UpdateEvery {
		if err := l.updateCheck(ctx, cfg, now); err != nil {
			return err
		}
	}
	if l.updateMode && now.Before(l.holdUntil) {
		// A 426 holds: only the hourly health report, and its retry.
		if now.Sub(l.lastReport) >= FullEvery || (l.healthRetry && !now.Before(l.healthUntil)) {
			return l.report(ctx, cfg, now, true)
		}
		return nil
	}
	if now.Before(l.holdUntil) || now.Before(l.backoffUntil) {
		return nil
	}
	if ok, err := l.probe(ctx, cfg, now); err != nil || !ok {
		return err
	}
	st, err := l.d.LoadState(cfg.FolderID)
	if err != nil {
		l.logf("couldn't read the sync state: %v", err)
		l.backoff(now, 0, &l.passFails)
		return nil
	}
	// Read-only, a local change can't trigger a pass, so the walk is skipped (the pass takes
	// its own snapshot).
	local, observed := false, false
	if !l.readOnly {
		local, observed = l.det.Changed(ctx, cfg.Folder, st), true
	}
	var ch *api.ChangesResp
	if c, cerr := l.d.Changes(ctx, cfg.FolderID); cerr != nil {
		if err := l.outcome(ctx, cfg, now, cerr, "change check"); err != nil {
			return err
		}
		if now.Before(l.holdUntil) || now.Before(l.backoffUntil) {
			return nil
		}
	} else {
		ch = &c
		l.chFails = 0
		if l.updateMode {
			l.logf("the server accepts this Bridget again")
			l.updateMode, l.minVersion = false, ""
		}
	}
	remote := ch != nil && l.remoteChanged(*ch, st)
	full := l.lastPass.IsZero() || now.Sub(l.lastPass) >= FullEvery
	trigger := full || wake || l.forcePass || (!l.readOnly && (local || remote))
	if !trigger {
		if l.healthRetry && !now.Before(l.healthUntil) {
			return l.report(ctx, cfg, now, true)
		}
		return nil
	}
	if !observed {
		l.det.Observe(ctx, cfg.Folder, st)
	}
	return l.pass(ctx, cfg, now, st, ch, why(full, wake, l.forcePass, local, remote))
}

func why(full, wake, force, local, remote bool) string {
	switch {
	case wake:
		return "wake"
	case force:
		return "permission granted"
	case local && remote:
		return "local and remote changes"
	case local:
		return "local change"
	case remote:
		return "remote change"
	case full:
		return "hourly"
	}
	return ""
}

func (l *loop) remoteChanged(c api.ChangesResp, st state.State) bool {
	k := keyOf(c)
	if k.head == st.HeadVersion && k.docs == st.DocumentsChangedAt {
		return false
	}
	// Values the last completed pass already started from are not new (a pass that couldn't
	// move the state, such as a read-only one, would otherwise run every minute).
	return l.remoteBase == nil || *l.remoteBase != k
}

// pass runs one pass; before is the state the tick read (what the pass starts from).
func (l *loop) pass(ctx context.Context, cfg config.Config, now time.Time, before state.State, ch *api.ChangesResp, reason string) error {
	l.lastPass = now
	l.forcePass = false
	rep, err := l.d.Pass(ctx)
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	switch {
	case rep.LockBusy:
		l.logf("pass (%s): another sync is running; skipped", reason)
		return nil
	case rep.SignedOut:
		return l.stop("signed out")
	case rep.ClaimHeld != nil:
		return l.stop("another computer syncs this folder now (claim_held)")
	case rep.UpdateRequired != "":
		return l.updateRequired(ctx, cfg, now, rep.UpdateRequired)
	case rep.Disabled:
		l.logf("pass (%s): sync is turned off for this workspace; checking again in an hour", reason)
		l.holdUntil = now.Add(FullEvery)
		return nil
	case rep.Unavailable:
		l.logf("pass (%s): the server is unavailable", reason)
		l.backoff(now, 0, &l.passFails)
		return nil
	case err != nil && rep.Conditions == nil:
		l.logf("pass (%s) failed: %v", reason, err)
		l.backoff(now, 0, &l.passFails)
		return nil
	}
	l.passFails, l.chFails = 0, 0
	l.d.PassOK()
	if rep.Exec.ReadOnly != l.readOnly {
		if rep.Exec.ReadOnly {
			l.logf("read-only (Pro required): passes run hourly")
		} else {
			l.logf("no longer read-only")
		}
	}
	l.readOnly = rep.Exec.ReadOnly
	if after, lerr := l.d.LoadState(cfg.FolderID); lerr == nil {
		l.det.Settle(before, after)
		if ch != nil {
			k := keyOf(*ch)
			l.remoteBase = &k
			if k.docs != after.DocumentsChangedAt {
				if serr := l.d.StoreDocumentsChangedAt(ctx, cfg.FolderID, k.docs); serr != nil {
					l.logf("couldn't record the documents stamp: %v", serr)
				}
			}
		}
	} else {
		l.logf("couldn't read the sync state after the pass: %v", lerr)
	}
	l.logPass(reason, rep, err)
	l.lastConds = rep.Conditions
	return l.report(ctx, cfg, now, true)
}

func (l *loop) logPass(reason string, rep bsync.Report, err error) {
	x := rep.Exec
	status := topStatus(rep.Conditions)
	if err != nil {
		l.logf("pass (%s): %s (%v)", reason, status, err)
		return
	}
	l.logf("pass (%s): %s; %d up, %d down, %d merged, %d deleted, %d removed here", reason, status, x.Uploaded, x.Downloaded, x.Merged, x.Deleted, x.LocalDeleted)
	for _, c := range x.Conflicts {
		l.logf("conflict: %s", c.Path)
	}
}

// outcome applies an error from /v1/changes or /v1/health. A non-nil return ends Run.
func (l *loop) outcome(ctx context.Context, cfg config.Config, now time.Time, err error, what string) error {
	var e *api.Error
	isE := errors.As(err, &e)
	if min, ok := api.IsUpdateRequired(err); ok {
		return l.updateRequired(ctx, cfg, now, min)
	}
	if _, _, _, ok := api.IsClaimHeld(err); ok {
		return l.stop("another computer syncs this folder now (claim_held)")
	}
	switch {
	case api.IsSignedOut(err):
		return l.stop("signed out")
	case api.IsDisabled(err):
		l.logf("%s: sync is turned off for this workspace; checking again in an hour", what)
		l.holdUntil = now.Add(FullEvery)
	case api.IsProRequired(err):
		l.readOnly = true
	case api.IsUnavailable(err) || api.IsRateLimited(err) || api.IsBusy(err):
		l.logf("%s: %v", what, err)
		var ra time.Duration
		if isE {
			ra = e.RetryAfter
		}
		l.backoff(now, ra, &l.chFails)
	default:
		l.logf("%s failed: %v", what, err)
		l.backoff(now, 0, &l.chFails)
	}
	return nil
}

// backoff doubles the wait from Tick on each consecutive failure counted in fails (change
// checks and passes count separately, so a working change check doesn't reset a failing
// pass's backoff), at least Retry-After, at most MaxBackoff.
func (l *loop) backoff(now time.Time, retryAfter time.Duration, fails *int) {
	l.backoffUntil = now.Add(l.wait(retryAfter, fails))
}

// wait counts one more failure in fails and returns the next wait (see backoff).
func (l *loop) wait(retryAfter time.Duration, fails *int) time.Duration {
	*fails++
	d := MaxBackoff
	if *fails <= 10 {
		d = Tick << (*fails - 1)
	}
	if retryAfter > d {
		d = retryAfter
	}
	if d > MaxBackoff {
		d = MaxBackoff
	}
	l.logf("next try in %s", d)
	return d
}

// updateCheck is the periodic update check (and a 426's): it reads the release channel and, only
// when the user chose automatic updates, installs a newer version (ErrRestart after an
// install). Without automatic updates nothing installs: the newer version is reported as
// update_available{required: false} in every health post until it is installed (D4 revised).
func (l *loop) updateCheck(ctx context.Context, cfg config.Config, now time.Time) error {
	l.lastUpdate, l.updateTick = now, true
	before := l.updateJSON(cfg)
	c, err := l.d.CheckUpdate(ctx)
	if c.BadVersion != "" || err == nil {
		l.badVersion = c.BadVersion
	}
	switch {
	case err != nil:
		l.logf("update check failed: %v", err) // keep what the last check found
	case !c.Newer:
		l.check, l.installFailed = &c, nil
		if c.Latest != l.loggedLatest {
			l.logf("update check: %s is the latest release; nothing to install", c.Latest)
			l.loggedLatest = c.Latest
		}
	case c.Refused():
		l.check, l.installFailed = &c, nil
		l.logf("Bridget %s is out, but %s stopped working here, so it isn't installed", c.Latest, c.BadVersion)
	case cfg.AutoUpdate && l.installFailed != nil && l.installFailed.Version == clip(c.Latest, 64) && now.Sub(l.installTried) < InstallRetryEvery:
		l.check = &c // this version failed to install recently: keep reporting it, retry later
	case cfg.AutoUpdate:
		l.check = &c
		updated, ierr := l.d.InstallUpdate(ctx, c.Latest)
		if updated {
			if ierr != nil {
				l.logf("%v", ierr)
			}
			l.logf("updated to %s; restarting", c.Latest)
			return ErrRestart
		}
		var uf *UpdateFailure
		switch {
		case errors.As(ierr, &uf):
			l.logf("update failed: %v", uf)
			l.installFailed = &api.UpdateFailed{Version: clip(uf.Version, 64), ReasonCode: uf.Code, Reason: clip(uf.Reason, 200)}
			l.installTried = now
		case ierr != nil:
			l.logf("update not installed: %v", ierr)
		}
	default:
		l.check, l.installFailed = &c, nil
		l.logf("Bridget %s is available (automatic updates are off)", c.Latest)
	}
	if l.updateJSON(cfg) != before {
		return l.report(ctx, cfg, now, false)
	}
	return nil
}

// updateConds is the update part of a health report.
//
//   - A 426 holds: update_available{required: true} with the channel's newer version, or the
//     426's min_client_version. With it, update_failed when the required version is the one a
//     rollback refused, when an automatic install failed, or,
//     with automatic updates, when the channel has nothing newer (no_release).
//   - Otherwise: update_failed after a failed automatic install or for a refused version, and
//     update_available{required: false} for a newer version when automatic updates are off.
func (l *loop) updateConds(cfg config.Config) (*api.UpdateAvailable, *api.UpdateFailed) {
	crashed := func() *api.UpdateFailed {
		return &api.UpdateFailed{Version: clip(l.badVersion, 64), ReasonCode: api.UpdateFailedCrashed, Reason: CrashReason}
	}
	var failed *api.UpdateFailed
	if l.installFailed != nil {
		u := *l.installFailed
		failed = &u
	}
	if l.updateMode {
		ver := l.minVersion
		if l.check != nil && l.check.Newer && semverRE.MatchString(l.check.Latest) {
			ver = l.check.Latest
		}
		var avail *api.UpdateAvailable
		if semverRE.MatchString(ver) {
			avail = &api.UpdateAvailable{Version: ver, Required: true}
		}
		switch {
		case l.badVersion != "" && (ver == l.badVersion || (l.check != nil && l.check.Refused())):
			failed = crashed()
		case failed != nil:
		case cfg.AutoUpdate && l.check != nil && !l.check.Newer && ver != "":
			// No version to name (a 426 without min_client_version): no no_release, which
			// the server would refuse.
			failed = &api.UpdateFailed{Version: clip(ver, 64), ReasonCode: api.UpdateFailedNoRelease}
		}
		return avail, failed
	}
	if l.check == nil || !l.check.Newer {
		return nil, failed
	}
	if l.check.Refused() {
		return nil, crashed()
	}
	if !cfg.AutoUpdate && semverRE.MatchString(l.check.Latest) {
		return &api.UpdateAvailable{Version: l.check.Latest}, failed
	}
	return nil, failed
}

func (l *loop) updateJSON(cfg config.Config) string {
	a, f := l.updateConds(cfg)
	b, _ := json.Marshal([]any{a, f, l.updateMode})
	return string(b)
}

// semverRE is the server's strict semver for update_available.version.
var semverRE = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// updateRequired handles a 426: check for an update now (once per tick; it installs only with
// automatic updates), then hold until the next update check, reporting the update conditions
// hourly and making no other calls. Review Focus 5: a refused version is never
// reinstalled, so this never loops.
func (l *loop) updateRequired(ctx context.Context, cfg config.Config, now time.Time, min string) error {
	l.logf("the server requires Bridget %s or newer", min)
	l.updateMode, l.minVersion = true, min
	if !l.updateTick {
		if err := l.updateCheck(ctx, cfg, now); err != nil {
			return err
		}
	}
	l.holdUntil = l.lastUpdate.Add(RequiredHold)
	return l.report(ctx, cfg, now, false)
}

// probe guards a read of a privacy-protected folder (macOS): a read blocked on an
// unanswered prompt times out and reports permission_needed, and while it stays blocked
// later ticks skip without starting another read (Review Focus 3).
//
// ok is false when the tick must skip; a non-nil error (a report that must stop the loop)
// ends Run.
func (l *loop) probe(ctx context.Context, cfg config.Config, now time.Time) (ok bool, err error) {
	folders := l.d.Protected(cfg.Folder)
	if len(folders) == 0 {
		return true, nil
	}
	if l.probing != nil {
		select {
		case err := <-l.probing:
			l.probing = nil
			return l.probeResult(ctx, cfg, now, folders, err)
		default:
			l.logf("still waiting for permission to read %s; skipped", cfg.Folder)
			return false, nil
		}
	}
	done := make(chan error, 1)
	root := cfg.Folder
	go func() { done <- l.d.ReadDir(root) }()
	select {
	case err := <-done:
		return l.probeResult(ctx, cfg, now, folders, err)
	case <-l.d.After(ProbeTimeout):
		l.probing = done
		l.logf("reading %s timed out (a privacy prompt may be waiting)", cfg.Folder)
		return false, l.permissionNeeded(ctx, cfg, now, folders)
	case <-ctx.Done():
		l.probing = done
		return false, nil
	}
}

func (l *loop) probeResult(ctx context.Context, cfg config.Config, now time.Time, folders []string, err error) (bool, error) {
	if errors.Is(err, fs.ErrPermission) {
		l.logf("no permission to read %s", cfg.Folder)
		return false, l.permissionNeeded(ctx, cfg, now, folders)
	}
	if l.permNeed != nil {
		l.logf("permission to read %s granted", cfg.Folder)
		l.permNeed = nil
		l.forcePass = true
	}
	return true, nil // other errors (a missing root) are the pass's to report
}

func (l *loop) permissionNeeded(ctx context.Context, cfg config.Config, now time.Time, folders []string) error {
	l.permNeed = folders
	return l.report(ctx, cfg, now, false)
}

// report posts the current conditions: the last pass's, plus permission_needed and the update
// conditions when they stand; while a 426 holds, only the update conditions (stale ones are
// dropped, A3). always=false skips a report identical to the last one sent. A 400 is logged
// and never retried; any other failure (5xx, offline) is retried on a later tick, on its own
// backoff clock (healthUntil), so it never delays a pass.
func (l *loop) report(ctx context.Context, cfg config.Config, now time.Time, always bool) error {
	c := &api.Conditions{}
	if !l.updateMode {
		c = cloneConditions(l.lastConds)
		if l.permNeed != nil {
			c.PermissionNeeded = &api.Folders{Folders: append([]string(nil), l.permNeed...)}
		}
	}
	c.UpdateAvailable, c.UpdateFailed = l.updateConds(cfg)
	api.TrimConditions(c, HealthMaxBytes)
	b, _ := json.Marshal(c)
	if !always && string(b) == l.lastPosted {
		return nil
	}
	status := topStatus(c)
	l.lastReport = now
	err := l.d.Health(ctx, cfg.FolderID, api.HealthBody{Conditions: c})
	_ = l.d.SaveLastHealth(service.LastHealth{At: now.UTC(), Status: status, Sent: err == nil})
	var e *api.Error
	isE := errors.As(err, &e)
	_, _, _, claimHeld := api.IsClaimHeld(err)
	switch {
	case err == nil:
		l.lastPosted, l.healthRetry, l.healthFails = string(b), false, 0
		l.logf("health: %s", status)
	case isE && e.Status == 400:
		l.lastPosted, l.healthRetry, l.healthFails = string(b), false, 0
		l.logf("health: refused (400), not retried")
	case api.IsSignedOut(err):
		return l.stop("signed out")
	case claimHeld:
		return l.stop("another computer syncs this folder now (claim_held)")
	default:
		l.healthRetry = true
		l.logf("health: not delivered (%v)", err)
		var ra time.Duration
		if isE {
			ra = e.RetryAfter
		}
		l.healthUntil = now.Add(l.wait(ra, &l.healthFails))
	}
	return nil
}

// stop removes the OS registration, then ends Run with exit 0. Every exit-0
// path uninstalls first, on every OS.
func (l *loop) stop(why string) error {
	l.logf("%s; removing the background app", why)
	if err := l.d.Uninstall(); err != nil {
		l.logf("couldn't remove the background app: %v", err)
	}
	return errStop
}

func cloneConditions(c *api.Conditions) *api.Conditions {
	out := &api.Conditions{}
	if c == nil {
		return out
	}
	b, err := json.Marshal(c)
	if err == nil {
		_ = json.Unmarshal(b, out)
	}
	return out
}

// topStatus is the condition the server ranks first (Global Constraints "Health statuses"),
// or ok.
func topStatus(c *api.Conditions) string {
	if c == nil {
		return "ok"
	}
	switch {
	case c.UpdateAvailable != nil && c.UpdateAvailable.Required:
		return "update_available"
	case c.SyncPaused != nil:
		return "sync_paused"
	case c.FolderMissing != nil:
		return "folder_missing"
	case c.PermissionNeeded != nil:
		return "permission_needed"
	case c.StorageFull != nil:
		return "storage_full"
	case c.DeletesHeld != nil:
		return "deletes_held"
	case c.DocumentsHeld != nil:
		return "documents_held"
	case c.RemovalsHeld != nil:
		return "removals_held"
	case c.UpdateAvailable != nil:
		return "update_available"
	case c.UpdateFailed != nil:
		return "update_failed"
	case c.IcloudSkipped != nil:
		return "icloud_skipped"
	}
	return "ok"
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}
