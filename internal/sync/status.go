package sync

import (
	"context"
	"runtime"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/classify"
	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
	"github.com/aiblewmymind/bridget-cli/internal/scan"
	"github.com/aiblewmymind/bridget-cli/internal/state"
	"github.com/aiblewmymind/bridget-cli/internal/trash"
)

// StatusReport describes the folder without changing anything (no lock, no writes).
type StatusReport struct {
	Config          config.Config
	Plan            classify.Plan
	Conflicts       []classify.Skipped
	NotSynced       []classify.Skipped
	Held            []string
	Projects        []api.Project
	ProjectsOmitted []string
	InProject       map[string]int // project path → shared files that sit inside it
	TrashBytes      int64
	TrashWarning    string
	Offline         bool
	SignedOut       bool
	LastHead        string
}

// Status scans and classifies without executing. It never writes the folder or the state.
func Status(ctx context.Context, o Options) (StatusReport, error) {
	var r StatusReport
	cfg := o.Config
	r.Config = cfg
	st, err := state.Load(paths.FolderState(cfg.FolderID))
	if err != nil {
		return r, err
	}
	r.LastHead = st.HeadVersion
	r.Held = st.Held
	if sz, err := trash.Size(cfg.FolderID); err == nil {
		r.TrashBytes = sz
		if sz > trash.WarnBytes {
			r.TrashWarning = TrashWarning(sz)
		}
	}
	var sr api.StateResp
	if o.Client != nil {
		sr, err = o.Client.State(ctx, false)
	}
	if o.Client == nil || err != nil {
		r.SignedOut = err != nil && api.IsSignedOut(err)
		r.Offline = !r.SignedOut
		sr = api.StateResp{Limits: api.DefaultLimits, Head: api.Head{Generation: st.HeadGeneration}}
	}
	sc, err := scan.Run(ctx, scan.Options{Root: cfg.Folder, Limits: sr.Limits, DocTypes: sr.DocumentTypes, ServerExcludes: sr.Excludes, ServerOwned: sr.ServerOwned, Prev: st, Attr: o.Attr, Now: o.now()})
	if err != nil {
		return r, err
	}
	r.Projects, r.ProjectsOmitted = sc.Projects, sc.ProjectsOmitted
	if r.Offline || r.SignedOut {
		return r, nil
	}
	plan := classify.Build(classify.Input{Prev: st, Local: sc, Server: sr, OS: runtime.GOOS})
	r.Plan = plan
	for p, e := range st.Files {
		if e.Conflict != nil {
			r.Conflicts = append(r.Conflicts, classify.Skipped{Path: p, Reason: e.Conflict.CopyPath})
		}
	}
	r.NotSynced = append(append(r.NotSynced, plan.Frozen...), plan.NotDownloaded...)
	r.InProject = map[string]int{}
	for _, s := range plan.NotDownloaded {
		if s.Reason == "in_project" {
			for _, d := range sc.SkipSet() {
				if s.Path == d || len(s.Path) > len(d) && s.Path[:len(d)+1] == d+"/" {
					r.InProject[d]++
				}
			}
		}
	}
	return r, nil
}
