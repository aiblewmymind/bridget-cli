package sync

import (
	"io"
	"os"
	"sort"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/classify"
	"github.com/aiblewmymind/bridget-cli/internal/exec"
	"github.com/aiblewmymind/bridget-cli/internal/scan"
	"github.com/aiblewmymind/bridget-cli/internal/state"
)

// Background mode of the pass ( "Unattended delete policy"; Global Constraints "No
// background confirmation", "Holds, by direction", "Recovery"). A background pass never
// confirms past the delete guard: the deletes it would ask about, or that exceed the rolling
// 24 h budget, are held in the state file, and everything else in the plan still runs.

// HoldDays is how long a hold lasts before it expires.
const HoldDays = 7

const (
	holdTTL           = HoldDays * 24 * time.Hour
	budgetWindow      = 24 * time.Hour
	storageRetry      = 24 * time.Hour
	maxCondPaths      = 20
	reasonStorage     = "storage_full"
	reasonKindWaiting = "kind_change_waiting" // a kind-change pair waiting while the guard asks
)

// Holds are the holds a background pass took this pass.
type Holds []state.Hold

// bgDeletesSince counts the background server deletes in the 24 h before now.
func bgDeletesSince(st *state.State, now time.Time) int {
	n := 0
	for _, t := range st.BgDeletes {
		if now.Sub(t) < budgetWindow {
			n++
		}
	}
	return n
}

// holdBackground takes the deletes a background pass may not run out of the plan (pure).
//   - Every non-kind-change document delete is held: documents are never deleted in the
//     background, folder→Bridget direction.
//   - Non-kind-change text deletes run up to the budget: limit − background deletes in the last
//     24 h, and never more than the server's per-pass limit leaves after the kind changes. The
//     rest are held. Kind-change deletes are never trimmed, so a delete/upload pair stays
//     together.
//   - If the guard would still ask (the head is truncated, or the kind changes alone pass the
//     limit), every non-kind server delete is held and the kind-change pairs wait for a later
//     pass (not held: nothing was removed from the folder).
//   - On a local mass delete, the local deletes other than expired to_local holds are held.
//
// mass_delete and local_mass_delete confirms are cleared; a recovery confirm stays.
func holdBackground(p classify.Plan, st *state.State, limit int, now time.Time) (classify.Plan, Holds) {
	if limit <= 0 {
		limit = 1
	}
	var holds Holds
	hold := func(path, dir string, doc bool) {
		holds = append(holds, state.Hold{Path: path, Dir: dir, Doc: doc, Since: now})
	}
	budgetHold := func(path string) {
		holds = append(holds, state.Hold{Path: path, Dir: state.HoldToServer, Budget: true, Since: now})
	}
	// Documents.
	var docs []classify.DocDelete
	kinds := 0
	for _, d := range p.DocDeletes {
		if d.KindChange {
			docs = append(docs, d)
			kinds++
			continue
		}
		hold(d.Path, state.HoldToServer, true)
	}
	p.DocDeletes = docs
	for _, d := range p.TextDeletes {
		if d.KindChange {
			kinds++
		}
	}
	// Text: the rolling budget.
	allowed := min(limit-bgDeletesSince(st, now), limit-kinds)
	var texts []classify.TextDelete
	kept := 0
	for _, d := range p.TextDeletes {
		switch {
		case d.KindChange:
			texts = append(texts, d)
		case kept < allowed:
			texts = append(texts, d)
			kept++
		default:
			budgetHold(d.Path)
		}
	}
	p.TextDeletes = texts
	// The guard, on what is left.
	if n := len(p.TextDeletes) + len(p.DocDeletes); n > limit || (p.Truncated && n > 0) {
		waiting := map[string]bool{}
		for _, d := range p.TextDeletes {
			if d.KindChange {
				waiting[d.Path] = true
			} else {
				hold(d.Path, state.HoldToServer, false)
			}
		}
		for _, d := range p.DocDeletes {
			waiting[d.Path] = true // kind changes only by now
		}
		p.TextDeletes, p.DocDeletes = nil, nil
		for _, w := range sortedKeys(waiting) {
			p.Frozen = append(p.Frozen, classify.Skipped{Path: w, Reason: reasonKindWaiting})
		}
		p.TextUploads = filterOut(p.TextUploads, func(u classify.TextUpload) bool { return waiting[u.Path] })
		p.DocUploads = filterOut(p.DocUploads, func(u classify.DocUpload) bool { return waiting[u.Path] })
	}
	p.ServerDeleteCount = len(p.TextDeletes) + len(p.DocDeletes)
	// Local mass delete.
	expired := setOf(st.BgExpired)
	if classify.CountLocalDeletes(p.LocalDeletes, expired) > limit {
		var keep []string
		for _, l := range p.LocalDeletes {
			if expired[l] {
				keep = append(keep, l)
				continue
			}
			hold(l, state.HoldToLocal, false)
		}
		p.LocalDeletes = keep
	}
	if p.NeedsConfirm != nil && p.NeedsConfirm.Reason != "recovery" {
		p.NeedsConfirm = nil
	}
	if p.NeedsConfirm == nil && len(p.Held) > 0 {
		// A guard confirm masked the recovery one (background never accepts local files).
		p.NeedsConfirm = &classify.Confirm{Reason: "recovery", Held: len(p.Held)}
	}
	return p, holds
}

func filterOut[T any](xs []T, drop func(T) bool) []T {
	var out []T
	for _, x := range xs {
		if !drop(x) {
			out = append(out, x)
		}
	}
	return out
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// releaseBudgetHolds drops budget holds, oldest first, while the rolling 24 h window has room,
// so their deletes run normally within the budget this pass ( at most
// delete_guard.limit background deletes per 24 hours). It returns the released holds, so a
// delete re-held this pass keeps its original date.
func releaseBudgetHolds(st *state.State, limit int, now time.Time) map[string]state.Hold {
	if limit <= 0 {
		limit = 1
	}
	room := limit - bgDeletesSince(st, now)
	var budget []state.Hold
	var keep []state.Hold
	for _, h := range st.BgHolds {
		if h.Budget {
			budget = append(budget, h)
		} else {
			keep = append(keep, h)
		}
	}
	sort.SliceStable(budget, func(i, j int) bool { return budget[i].Since.Before(budget[j].Since) })
	released := map[string]state.Hold{}
	for _, h := range budget {
		if len(released) < room {
			released[h.Path] = h
		} else {
			keep = append(keep, h)
		}
	}
	st.BgHolds = keep
	return released
}

func setOf(xs []string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

func serverPaths(sr api.StateResp) map[string]bool {
	m := make(map[string]bool, len(sr.Files)+len(sr.Documents))
	for _, f := range sr.Files {
		m[f.Path] = true
	}
	for _, d := range sr.Documents {
		m[d.Path] = true
	}
	return m
}

// expireHolds applies the per-direction rules to the holds before classify (Global
// Constraints "Holds, by direction"). local reports whether a path exists in the folder and
// whether it changed against st.Files[path].
//   - to_server: dropped when the server no longer has the path or the file is back locally;
//     after HoldDays the state entry goes too, so this pass downloads the file back.
//   - to_local: dropped when the server has the path again, the local file is gone, or it
//     changed (an edit is a keep: classify re-adds it); after HoldDays it moves to BgExpired and
//     this pass applies the local delete.
func expireHolds(st *state.State, sr api.StateResp, local func(string) (exists, changed bool), now time.Time) {
	srv := serverPaths(sr)
	// Expired to_local deletes not yet applied stay, unless they became moot.
	var exp []string
	for _, p := range st.BgExpired {
		if exists, changed := local(p); exists && !changed && !srv[p] {
			exp = append(exp, p)
		}
	}
	st.BgExpired = exp
	var keep []state.Hold
	for _, h := range st.BgHolds {
		exists, changed := local(h.Path)
		expired := now.Sub(h.Since) >= holdTTL
		switch h.Dir {
		case state.HoldToServer:
			switch {
			case !srv[h.Path] || exists:
			case expired:
				delete(st.Files, h.Path)
			default:
				keep = append(keep, h)
			}
		case state.HoldToLocal:
			switch {
			case srv[h.Path] || !exists || changed:
			case expired:
				st.BgExpired = append(st.BgExpired, h.Path)
			default:
				keep = append(keep, h)
			}
		}
	}
	st.BgHolds = keep
}

// scanLocal answers expireHolds from the pass's own scan, so holds and classify agree.
func scanLocal(sc scan.Scan, st *state.State) func(string) (bool, bool) {
	return func(p string) (bool, bool) {
		if sc.IsUnreadable(p) {
			return true, false // unknown: never treated as gone or changed
		}
		lf, ok := sc.Files[p]
		if !ok {
			return false, false
		}
		pe, tracked := st.Files[p]
		if lf.Kind == scan.KindSkip {
			return true, false // not read (placeholder, unreadable): classify freezes it
		}
		if !tracked {
			return true, true
		}
		return true, classify.LocalChanged(pe, lf)
	}
}

// emptied: the folder scans empty while the state still has files.
func emptied(sc scan.Scan, st state.State) bool {
	return len(sc.Files) == 0 && len(st.Files) > 0
}

// rootProblem reports "missing" or "unreadable" for a linked folder root that can't be
// listed, or "" when it can.
func rootProblem(root string) string {
	f, err := os.Open(root)
	if err != nil {
		if os.IsNotExist(err) {
			return "missing"
		}
		return "unreadable"
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.IsDir() {
		return "missing"
	}
	if _, err := f.Readdirnames(1); err != nil && err != io.EOF {
		return "unreadable"
	}
	return ""
}

// storageWaiting: document uploads wait 24 h after a quota refusal.
func storageWaiting(st *state.State, now time.Time) bool {
	return !st.StorageFullAt.IsZero() && now.Sub(st.StorageFullAt) < storageRetry
}

// skipDocUploads takes document uploads out of the plan while storage is full. A text→document
// kind change keeps its pair together: the text delete waits too.
func skipDocUploads(p classify.Plan) classify.Plan {
	waiting := map[string]bool{}
	for _, u := range p.DocUploads {
		waiting[u.Path] = true
		p.Frozen = append(p.Frozen, classify.Skipped{Path: u.Path, Reason: reasonStorage})
	}
	p.DocUploads = nil
	p.TextDeletes = filterOut(p.TextDeletes, func(d classify.TextDelete) bool { return d.KindChange && waiting[d.Path] })
	p.ServerDeleteCount = len(p.TextDeletes) + len(p.DocDeletes)
	return p
}

// heldList is one hold condition: sorted paths (at most 20), the total, and the earliest
// hold's expiry. extra are paths waiting this pass without a hold (dated now).
func heldList(hs []state.Hold, extra []string, now time.Time) *api.HeldList {
	if len(hs)+len(extra) == 0 {
		return nil
	}
	paths := append([]string(nil), extra...)
	earliest := now
	if len(extra) == 0 {
		earliest = hs[0].Since
	}
	for _, h := range hs {
		paths = append(paths, h.Path)
		if h.Since.Before(earliest) {
			earliest = h.Since
		}
	}
	return &api.HeldList{Paths: firstSorted(paths), Total: len(paths), Until: earliest.Add(holdTTL).UTC().Format(time.RFC3339)}
}

func firstSorted(ps []string) []string {
	sort.Strings(ps)
	if len(ps) > maxCondPaths {
		ps = ps[:maxCondPaths]
	}
	return ps
}

// buildConditions is the health report of a completed background pass.
func buildConditions(st *state.State, sc scan.Scan, plan classify.Plan, now time.Time) *api.Conditions {
	c := &api.Conditions{}
	var toServerText, toServerDoc, toLocal []state.Hold
	for _, h := range st.BgHolds {
		switch {
		case h.Dir == state.HoldToLocal:
			toLocal = append(toLocal, h)
		case h.Doc:
			toServerDoc = append(toServerDoc, h)
		case h.Budget:
			// A budget hold releases itself once the 24 h window has room, so it is not put
			// to the user as deletes_held.
		default:
			toServerText = append(toServerText, h)
		}
	}
	var waiting []string
	for _, f := range plan.Frozen {
		if f.Reason == reasonKindWaiting {
			waiting = append(waiting, f.Path)
		}
	}
	c.DeletesHeld = heldList(toServerText, waiting, now)
	c.DocumentsHeld, c.RemovalsHeld = heldList(toServerDoc, nil, now), heldList(toLocal, nil, now)
	if storageWaiting(st, now) {
		c.StorageFull = &api.Empty{}
	}
	// Cloud-drive placeholders the pass didn't read.
	skipped := map[string]bool{}
	for _, lf := range sc.Files {
		if lf.Placeholder && lf.Kind == scan.KindSkip {
			skipped[lf.Path] = true
		}
	}
	for _, f := range plan.Frozen {
		if lf, ok := sc.Files[f.Path]; ok && lf.Placeholder && f.Reason == "held" {
			skipped[f.Path] = true
		}
	}
	if len(skipped) > 0 {
		ps := make([]string, 0, len(skipped))
		for p := range skipped {
			ps = append(ps, p)
		}
		c.IcloudSkipped = &api.SkippedList{Paths: firstSorted(ps), Total: len(ps)}
	}
	return c
}

// clearResolvedHolds drops the holds a foreground pass resolved, after its execute:
//   - to_server: the entry is gone (deleted or forgotten), the server no longer has the path,
//     or the file is in the folder and tracked again (local == server);
//   - to_local: the entry is gone (the local delete ran), the pass re-added it, or the server
//     has the path again.
func clearResolvedHolds(st *state.State, sc scan.Scan, sr api.StateResp, plan classify.Plan) {
	if len(st.BgHolds) == 0 && len(st.BgExpired) == 0 {
		return
	}
	srv := serverPaths(sr)
	uploaded := map[string]bool{}
	for _, u := range plan.TextUploads {
		uploaded[u.Path] = true
	}
	for _, u := range plan.DocUploads {
		uploaded[u.Path] = true
	}
	var keep []state.Hold
	for _, h := range st.BgHolds {
		_, tracked := st.Files[h.Path]
		_, local := sc.Files[h.Path]
		switch {
		case !tracked:
		case h.Dir == state.HoldToServer && (!srv[h.Path] || local):
		case h.Dir == state.HoldToLocal && (uploaded[h.Path] || srv[h.Path]):
		default:
			keep = append(keep, h)
		}
	}
	st.BgHolds = keep
	var exp []string
	for _, p := range st.BgExpired {
		if _, tracked := st.Files[p]; tracked {
			exp = append(exp, p)
		}
	}
	st.BgExpired = exp
}

// recordBackground updates the state after a background pass's execute: the server deletes it
// made count toward the 24 h budget, a quota refusal starts the storage wait, and expired
// to_local deletes that ran are done.
func recordBackground(st *state.State, planned []string, res exec.Result, now time.Time) {
	var recent []time.Time
	for _, t := range st.BgDeletes {
		if now.Sub(t) < budgetWindow {
			recent = append(recent, t)
		}
	}
	for _, p := range planned {
		if _, ok := st.Files[p]; !ok {
			recent = append(recent, now)
		}
	}
	st.BgDeletes = recent
	if res.MassDelete != nil {
		// The server's guard refused: the deletes that didn't run are held, never retried
		// silently every pass.
		held := map[string]bool{}
		for _, h := range st.BgHolds {
			held[h.Path] = true
		}
		for _, p := range planned {
			if _, ok := st.Files[p]; ok && !held[p] {
				st.BgHolds = append(st.BgHolds, state.Hold{Path: p, Dir: state.HoldToServer, Since: now})
			}
		}
	}
	quota := false
	for _, n := range res.NotSynced {
		if n.Reason == "quota" {
			quota = true
		}
	}
	switch {
	case quota:
		st.StorageFullAt = now
	case !storageWaiting(st, now):
		st.StorageFullAt = time.Time{}
	}
	var exp []string
	for _, p := range st.BgExpired {
		if _, tracked := st.Files[p]; tracked {
			exp = append(exp, p)
		}
	}
	st.BgExpired = exp
}
