package agent

import (
	"context"

	"github.com/aiblewmymind/bridget-cli/internal/scan"
	"github.com/aiblewmymind/bridget-cli/internal/state"
)

// SnapshotFunc lists the folder's files with their size and mtime, skipping what a pass
// skips (scan.Stats in production).
type SnapshotFunc func(ctx context.Context, root string, excludes []string) (map[string]scan.Stat, error)

// absent marks a path the state has and the folder doesn't.
var absent = scan.Stat{Size: -1, MtimeNs: -1}

// discrepancies is every path where the folder and the state disagree: new or changed files
// map to their local stat, files the state has that the folder doesn't map to absent.
func discrepancies(local map[string]scan.Stat, st state.State) map[string]scan.Stat {
	out := map[string]scan.Stat{}
	for p, s := range local {
		e, ok := st.Files[p]
		if !ok || e.Size != s.Size || e.MtimeNs != s.MtimeNs {
			out[p] = s
		}
	}
	for p := range st.Files {
		if _, ok := local[p]; !ok {
			out[p] = absent
		}
	}
	return out
}

// Detector is the 60-second local change check: the folder's paths, sizes
// and mtimes against the last sync state, never hashing.
//
// Some disagreement outlives every pass: a video the pass skips is never in the state, a held
// delete keeps its state entry while the file is gone. So the check ignores a disagreement the
// last completed pass left untouched. Settle keeps, per path, a disagreement only when it
// existed before the pass (the tick's snapshot against the state the pass started from) and is
// the same after it (that snapshot against the state the pass saved). A disagreement the pass
// itself created (a file it downloaded, a file it moved to the trash) is not kept, so a user
// deleting the downloaded file or restoring the trashed one is still a change. Taking the
// snapshot before the pass means an edit made while the pass ran still counts too.
type Detector struct {
	snap     SnapshotFunc
	settled  bool
	baseline map[string]scan.Stat
	baseErr  string
	pending  map[string]scan.Stat
	pendErr  string
}

// NewDetector returns a detector over snap.
func NewDetector(snap SnapshotFunc) *Detector { return &Detector{snap: snap} }

// Observe takes the snapshot a later Settle compares, without judging it (a tick whose
// result couldn't trigger a pass skips the walk; the pass still needs a fresh snapshot).
func (d *Detector) Observe(ctx context.Context, root string, st state.State) {
	local, err := d.snap(ctx, root, st.Excludes)
	d.pending, d.pendErr = local, errString(err)
}

// Changed takes a snapshot of root and reports whether it shows something the last completed
// pass didn't account for. Before any pass completed, everything is a change. A snapshot
// error (the root went missing) is a change once, when it first appears or changes.
func (d *Detector) Changed(ctx context.Context, root string, st state.State) bool {
	d.Observe(ctx, root, st)
	if !d.settled {
		return true
	}
	if d.pendErr != d.baseErr {
		return true
	}
	if d.pendErr != "" {
		return false
	}
	for p, s := range discrepancies(d.pending, st) {
		if b, ok := d.baseline[p]; !ok || b != s {
			return true
		}
	}
	return false
}

// Settle records what a completed pass left over: the disagreements between this tick's
// snapshot and the state, present and identical before the pass (before) and after it (after).
func (d *Detector) Settle(before, after state.State) {
	d.settled = true
	d.baseErr = d.pendErr
	d.baseline = map[string]scan.Stat{}
	if d.pending == nil {
		return
	}
	pre := discrepancies(d.pending, before)
	for p, s := range discrepancies(d.pending, after) {
		if b, ok := pre[p]; ok && b == s {
			d.baseline[p] = s
		}
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
