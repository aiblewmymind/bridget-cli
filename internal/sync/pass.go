// Package sync runs one sync pass: claim → state → scan → classify → guard → execute → save.
package sync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/classify"
	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/exec"
	"github.com/aiblewmymind/bridget-cli/internal/lock"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
	"github.com/aiblewmymind/bridget-cli/internal/scan"
	"github.com/aiblewmymind/bridget-cli/internal/state"
	"github.com/aiblewmymind/bridget-cli/internal/trash"
)

type Options struct {
	Config       config.Config
	Label        string
	AllowDeletes bool
	AcceptLocal  bool
	Deadline     time.Time
	Client       *api.Client
	LockWait     time.Duration // default 30 s (hook mode 2 s)
	Attr         scan.AttrReader
	Fail         func(op string) bool // test failpoint passed to the executor
	Now          func() time.Time
	// UpdateCheck returns the newest released version (checked every UpdateCheckEvery).
	UpdateCheck func(ctx context.Context) (string, error)
	// Between runs after classify, before execute (tests: an edit mid-pass).
	Between     func()
	MinInterval time.Duration
	// Background: the background app's pass. It never stops for a delete-guard
	// confirm: risky deletes are held and everything else runs. It reports Report.Conditions.
	Background bool
}

type ClaimInfo struct {
	Holder   string
	LastSeen time.Time
	Stale    bool
}

type Report struct {
	Exec            exec.Result
	Plan            classify.Plan
	NeedsConfirm    *classify.Confirm
	ClaimHeld       *ClaimInfo
	UpdateRequired  string
	SignedOut       bool
	Unavailable     bool
	Disabled        bool
	LockBusy        bool
	Projects        []api.Project
	ProjectsSent    bool
	ProjectsError   string
	TrashBytes      int64
	TrashWarning    string
	UpdateAvailable string
	NotSynced       []classify.Skipped
	// Conditions is a background pass's health report; nil for foreground passes
	// and for passes that stopped before deciding anything (signed out, claim held, offline).
	Conditions *api.Conditions
}

// ErrNotLinked means this computer has no linked folder (exit 8).
var ErrNotLinked = config.ErrNotLinked

func (o Options) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// Pass runs one sync pass.
func Pass(ctx context.Context, o Options) (Report, error) {
	var rep Report
	if o.LockWait == 0 {
		o.LockWait = 30 * time.Second
	}
	release, err := lock.Acquire(ctx, o.LockWait)
	if err != nil {
		if errors.Is(err, lock.ErrBusy) {
			rep.LockBusy = true
			return rep, nil
		}
		return rep, err
	}
	defer release()
	// The folder must still be the one this computer linked (review M12): an empty folder
	// recreated at the path, or an unmounted drive's mount point, would plan "everything
	// deleted".
	folderMissing := func(reason string, err error) (Report, error) {
		if o.Background {
			rep.Conditions = &api.Conditions{FolderMissing: &api.Reason{Reason: reason}}
		}
		return rep, err
	}
	if o.Background {
		// A missing or unreadable root is never "the user deleted everything".
		if why := rootProblem(o.Config.Folder); why != "" {
			return folderMissing(why, ErrFolderMismatch)
		}
	}
	idPath := filepath.Join(o.Config.Folder, scan.FolderIDFile)
	attr := o.Attr
	if attr == nil {
		attr = scan.DefaultAttr{}
	}
	if fi, lerr := os.Lstat(idPath); lerr == nil && attr.IsPlaceholder(idPath, fi) {
		return folderMissing("offline", ErrFolderIDOffline) // never opened: reading would download it (review M-e)
	}
	if _, serr := os.Lstat(filepath.Join(o.Config.Folder, "."+scan.FolderIDFile+".icloud")); serr == nil {
		return folderMissing("offline", ErrFolderIDOffline)
	}
	if id, rerr := os.ReadFile(idPath); rerr != nil || strings.TrimSpace(string(id)) != o.Config.FolderID {
		return folderMissing("mismatch", ErrFolderMismatch)
	}
	rep, err = passLocked(ctx, o, false)
	if errors.Is(err, exec.ErrPassExpired) {
		rep, err = passLocked(ctx, o, true)
	}
	if err == nil && rep.Exec.Recovery {
		// A bad base stopped the pass before any download or delete; continue as the
		// recovery pass.
		prev := rep.Exec
		rep, err = passLocked(ctx, o, true)
		rep.Exec.Uploaded += prev.Uploaded
		rep.Exec.Merged += prev.Merged
	}
	return rep, err
}

// ErrFolderIDOffline: the folder's id file is only in the cloud (evicted), so it can't be read.
var ErrFolderIDOffline = errors.New("couldn't read the folder's id file: it's only in your cloud drive right now. Open the folder or mark it \"always keep on this device\", then sync again")

// ErrFolderMismatch: the linked folder's id file is missing or different.
var ErrFolderMismatch = errors.New("the linked folder isn't the one this computer shares (its .amplifiers-folder-id is missing or different); nothing was changed. If the drive isn't connected, connect it; otherwise run Bridget setup again")

func projectsHash(ps []api.Project) string {
	b, _ := json.Marshal(api.CleanProjects(ps))
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func mapErr(rep *Report, err error) error {
	switch {
	case api.IsSignedOut(err):
		rep.SignedOut = true
	case api.IsDisabled(err):
		rep.Disabled = true
	default:
		if min, ok := api.IsUpdateRequired(err); ok {
			rep.UpdateRequired = min
			return nil
		}
		if h, ls, st, ok := api.IsClaimHeld(err); ok {
			rep.ClaimHeld = &ClaimInfo{h, ls, st}
			return nil
		}
		if api.IsUnavailable(err) || api.IsBusy(err) || api.IsRateLimited(err) || api.IsMayHaveSaved(err) {
			rep.Unavailable = true
			return nil
		}
		return err
	}
	return nil
}

func passLocked(ctx context.Context, o Options, retried bool) (Report, error) {
	var rep Report
	cfg := o.Config
	statePath := paths.FolderState(cfg.FolderID)
	st, err := state.Load(statePath)
	if err != nil {
		return rep, err
	}
	st.FolderID = cfg.FolderID
	// Folder claim before /state (C6).
	cr, err := o.Client.FolderClaim(ctx, cfg.FolderID, false)
	if err != nil {
		return rep, mapErr(&rep, err)
	}
	if cr.Outcome == "claimed" {
		st.ProjectsSent = "" // the claim just moved here: re-send the project list (R18)
	}
	sr, err := o.Client.State(ctx, o.AllowDeletes)
	if err != nil {
		return rep, mapErr(&rep, err)
	}
	sc, err := scan.Run(ctx, scan.Options{Root: cfg.Folder, Limits: sr.Limits, DocTypes: sr.DocumentTypes, ServerExcludes: sr.Excludes, ServerOwned: sr.ServerOwned, Prev: st, Attr: o.Attr, Now: o.now()})
	if err != nil {
		return rep, err
	}
	rep.Projects = sc.Projects
	now := o.now()
	in := classify.Input{Prev: st, Local: sc, Server: sr, AcceptLocal: o.AcceptLocal, AllowDeletes: o.AllowDeletes, OS: runtime.GOOS}
	var released map[string]state.Hold
	if o.Background {
		if emptied(sc, st) {
			// Emptied or unmounted under us: report and change nothing (Review Focus 1).
			rep.Conditions = &api.Conditions{FolderMissing: &api.Reason{Reason: "emptied"}}
			return rep, nil
		}
		expireHolds(&st, sr, scanLocal(sc, &st), now)
		released = releaseBudgetHolds(&st, sr.DeleteGuard.Limit, now)
		in.Prev = st
		in.Frozen = map[string]bool{}
		for _, h := range st.BgHolds {
			in.Frozen[h.Path] = true
		}
		in.ExpiredLocal = setOf(st.BgExpired)
	}
	st.Excludes = sr.Excludes
	plan := classify.Build(in)
	if o.Background {
		var held Holds
		plan, held = holdBackground(plan, &st, sr.DeleteGuard.Limit, now)
		if storageWaiting(&st, now) {
			plan = skipDocUploads(plan)
		}
		if plan.NeedsConfirm != nil { // recovery: the server head went backwards or state was lost
			rep.Plan = plan
			rep.Conditions = buildConditions(&st, sc, plan, now)
			rep.Conditions.SyncPaused = &api.Reason{Reason: "recovery"}
			return rep, nil
		}
		for i, h := range held {
			if r, ok := released[h.Path]; ok {
				held[i].Since = r.Since // re-held this pass: the hold keeps its date
			}
		}
		st.BgHolds = append(st.BgHolds, held...)
	}
	rep.Plan = plan
	if plan.NeedsConfirm != nil && plan.NeedsConfirm.Reason != "recovery" {
		rep.NeedsConfirm = plan.NeedsConfirm
		return rep, nil
	}
	if o.Between != nil {
		o.Between()
	}
	save := func() error { return state.Save(statePath, st) }
	var bgDeletes []string // non-kind-change server deletes this background pass may run
	if o.Background {
		for _, d := range plan.TextDeletes {
			if !d.KindChange {
				if _, ok := st.Files[d.Path]; ok {
					bgDeletes = append(bgDeletes, d.Path)
				}
			}
		}
	}
	res, err := exec.Run(ctx, exec.Env{
		Client: o.Client, Root: cfg.Folder, SyncID: sr.SyncID, Plan: plan, State: &st, Scan: sc,
		Bin: trash.Open(cfg.FolderID, now), Deadline: o.Deadline, Label: o.Label, Limits: sr.Limits,
		Attr: o.Attr, SaveState: save, Fail: o.Fail, MinInterval: o.MinInterval,
	})
	rep.Exec = res
	if o.Background {
		recordBackground(&st, bgDeletes, res, now)
		if err != nil {
			_ = save()
		}
	}
	if err != nil {
		if errors.Is(err, exec.ErrPassExpired) && !retried {
			return rep, err
		}
		return rep, err
	}
	if res.SignedOut {
		rep.SignedOut = true
	}
	if res.Disabled {
		rep.Disabled = true
	}
	if res.UpdateRequired != "" {
		rep.UpdateRequired = res.UpdateRequired
	}
	if res.Unavailable || res.Busy || res.Retry || res.RateLimited {
		rep.Unavailable = true
	}
	if res.MassDelete != nil && !o.Background {
		rep.NeedsConfirm = res.MassDelete
	}
	if plan.NeedsConfirm != nil && plan.NeedsConfirm.Reason == "recovery" {
		rep.NeedsConfirm = plan.NeedsConfirm
	}
	// Record the pass.
	if plan.HeadVersion != "" && !res.Recovery {
		if st.HeadGeneration <= plan.HeadGeneration {
			if st.HeadVersion == "" || st.HeadGeneration < plan.HeadGeneration {
				st.HeadVersion = plan.HeadVersion
			}
			st.HeadGeneration = max64(st.HeadGeneration, plan.HeadGeneration)
		}
	}
	if !res.Recovery {
		st.Held = plan.Held
		if len(plan.Held) == 0 && !res.Partial && !rep.Unavailable {
			st.Recovery = false
		} else if len(plan.Held) > 0 {
			st.Recovery = false // held paths stay held (Prev.Held) until --accept-local
		}
	}
	// Code projects: sent only when the list changed, never when read-only.
	if !res.ReadOnly && !rep.SignedOut && !rep.Unavailable {
		h := projectsHash(sc.Projects)
		if h != st.ProjectsSent {
			if _, perr := o.Client.Projects(ctx, cfg.FolderID, sc.Projects); perr != nil {
				switch {
				case api.IsSignedOut(perr):
					rep.SignedOut = true
				default:
					if min, ok := api.IsUpdateRequired(perr); ok {
						rep.UpdateRequired = min
					} else {
						rep.ProjectsError = perr.Error()
					}
				}
			} else {
				st.ProjectsSent = h
				rep.ProjectsSent = true
			}
		}
	}
	if !o.Background {
		clearResolvedHolds(&st, sc, sr, plan)
	}
	if err := save(); err != nil {
		return rep, err
	}
	if o.Background {
		rep.Conditions = buildConditions(&st, sc, plan, now)
	}
	// Trash upkeep.
	_, _ = trash.Prune(cfg.FolderID, cfg.KeepDays(), o.now())
	if sz, err := trash.Size(cfg.FolderID); err == nil {
		rep.TrashBytes = sz
		if sz > trash.WarnBytes {
			rep.TrashWarning = TrashWarning(sz)
		}
	}
	rep.NotSynced = notSynced(plan, res)
	// Daily update check, never blocking or changing the exit code.
	rep.UpdateAvailable = periodicUpdateCheck(ctx, o)
	return rep, nil
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// TrashWarning is the exact copy shown when safety copies pass 2 GiB.
func TrashWarning(bytes int64) string {
	return fmt.Sprintf("Bridget's safety copies of replaced files use %.1f GB. They're kept 30 days; `bridget restore --local` lists them.", float64(bytes)/1e9)
}

func notSynced(p classify.Plan, r exec.Result) []classify.Skipped {
	var out []classify.Skipped
	out = append(out, p.Frozen...)
	out = append(out, p.NotDownloaded...)
	out = append(out, r.NotSynced...)
	for _, d := range r.Deferred {
		out = append(out, classify.Skipped{Path: d.Path, Reason: d.Reason})
	}
	for _, h := range p.Held {
		out = append(out, classify.Skipped{Path: h, Reason: "held"})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// UpdateCheckEvery: how often a sync (the session-start hook, `bridget sync`) reads the release
// channel. Every 5 minutes until Bridget has a stable release, so a hot fix is offered within
// minutes; back to 24 h at the first stable release, with agent.UpdateEvery.
const UpdateCheckEvery = 5 * time.Minute

func periodicUpdateCheck(ctx context.Context, o Options) string {
	if o.UpdateCheck == nil {
		return o.Config.UpdateAvailable
	}
	cfg, err := config.Load()
	if err != nil {
		return ""
	}
	now := o.now()
	if now.Sub(time.Unix(cfg.LastUpdateCheck, 0)) < UpdateCheckEvery {
		return cfg.UpdateAvailable
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	v, err := o.UpdateCheck(cctx)
	cfg.LastUpdateCheck = now.Unix()
	if err == nil {
		cfg.UpdateAvailable = v
	}
	_ = config.Save(cfg)
	return cfg.UpdateAvailable
}

// ExitCode maps a pass to the exit-code table; precedence 8 > 7 > 4 > 3 > 2 > 6 > 5 > 1 > 0.
func ExitCode(r Report, err error) int {
	switch {
	case errors.Is(err, config.ErrNotLinked):
		return 8
	case r.UpdateRequired != "" || errors.Is(err, state.ErrNewerSchema):
		return 7
	case r.SignedOut:
		return 4
	case r.NeedsConfirm != nil:
		return 3
	case len(r.Exec.Conflicts) > 0:
		return 2
	case r.Exec.ReadOnly:
		return 6
	case r.Unavailable || r.Disabled || r.LockBusy || r.ClaimHeld != nil || r.Exec.Partial:
		return 5
	case err != nil:
		return 1
	}
	return 0
}

// Message is the plain summary (exact copy used by the skill).
func Message(r Report, err error) string {
	switch ExitCode(r, err) {
	case 8:
		return "Bridget isn't set up on this computer. Ask the user whether to connect this folder (Bridget's `connect_computer`)."
	case 7:
		return "Bridget needs an update; run `bridget update`."
	case 4:
		return "This computer is signed out. Run Bridget setup again."
	case 3:
		c := r.NeedsConfirm
		switch c.Reason {
		case "mass_delete":
			return fmt.Sprintf("This sync would delete %d files from your shared context. Ask the user; if it's intended, run `bridget sync --allow-deletes`.", c.Deletes)
		case "local_mass_delete":
			return fmt.Sprintf("This sync would delete %d files from this folder because they were removed from your shared context. Ask the user; if it's intended, run `bridget sync --allow-deletes`.", c.Deletes)
		default:
			return fmt.Sprintf("%d files in this folder aren't in your shared context yet. Ask the user whether to add them; if yes, run `bridget sync --accept-local`.", c.Held)
		}
	case 2:
		var lines []string
		for _, c := range r.Exec.Conflicts {
			by := c.By
			if by == "" {
				by = "another AI"
			}
			if c.Guarded {
				lines = append(lines, fmt.Sprintf("Someone else changed this task's status: %s now has %s's version; yours is next to it as %s.", c.Path, by, baseName(c.Copy)))
				continue
			}
			lines = append(lines, fmt.Sprintf("%s was changed here and by %s at the same time. Your version is kept; %s's is next to it as %s. Ask the user which to keep.", c.Path, by, by, baseName(c.Copy)))
		}
		return strings.Join(lines, "\n")
	case 6:
		return "Your Pro plan has lapsed: you're receiving changes, but yours aren't being shared."
	case 5:
		switch {
		case r.ClaimHeld != nil:
			m := fmt.Sprintf("Your other computer (%s) already syncs this folder, and your cloud drive keeps it up to date here.", r.ClaimHeld.Holder)
			if r.ClaimHeld.Stale {
				m += " If that computer is gone, run `bridget link --takeover`."
			}
			return m
		case r.LockBusy:
			return "Another sync is running."
		case r.Disabled:
			return "Context sync is off on the server just now. Nothing in this folder was changed."
		}
		e := r.Exec
		if e.Uploaded+e.Downloaded+e.Merged+e.Deleted+e.LocalDeleted > 0 {
			return "Bridget couldn't finish syncing just now; some files were updated and the rest will sync next time."
		}
		return "Bridget couldn't reach your shared context just now. Nothing in this folder was changed."
	case 1:
		if errors.Is(err, ErrFolderMismatch) || errors.Is(err, ErrFolderIDOffline) {
			return "Bridget stopped: " + err.Error() + "."
		}
		if err != nil {
			return "Bridget hit an error: " + err.Error()
		}
		return "Bridget hit an error."
	}
	e := r.Exec
	return fmt.Sprintf("Folder synced: %d sent, %d received, %d combined with changes from another AI.", e.Uploaded+e.Deleted, e.Downloaded+e.LocalDeleted, e.Merged)
}

func baseName(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

var _ fs.FileInfo
