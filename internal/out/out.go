// Package out renders a sync report as the plain summary or the --json shape the skill reads.
package out

import (
	"encoding/json"

	"github.com/aiblewmymind/bridget-cli/internal/classify"
	"github.com/aiblewmymind/bridget-cli/internal/sync"
)

type Conflict struct {
	Path string `json:"path"`
	Copy string `json:"copy"`
	By   string `json:"by"`
}

type NeedsConfirm struct {
	Reason  string `json:"reason"`
	Deletes int    `json:"deletes"`
	Limit   int    `json:"limit"`
	Held    int    `json:"held"`
}

type Sample struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type NotSynced struct {
	Counts map[string]int `json:"counts"`
	Sample []Sample       `json:"sample"`
}

type Project struct {
	Path    string  `json:"path"`
	Address *string `json:"address"`
}

type JSON struct {
	Exit            int           `json:"exit"`
	Uploaded        int           `json:"uploaded"`
	Downloaded      int           `json:"downloaded"`
	Merged          int           `json:"merged"`
	Deleted         int           `json:"deleted"`
	Conflicts       []Conflict    `json:"conflicts"`
	NeedsConfirm    *NeedsConfirm `json:"needs_confirm"`
	ReadOnly        bool          `json:"read_only"`
	Partial         bool          `json:"partial"`
	NotSynced       NotSynced     `json:"not_synced"`
	Projects        []Project     `json:"projects"`
	ProjectsError   string        `json:"projects_error,omitempty"`
	UpdateAvailable *string       `json:"update_available"`
	TrashBytes      int64         `json:"trash_bytes"`
	TrashWarning    *string       `json:"trash_warning"`
	Message         string        `json:"message"`
}

// FromReport builds the --json body.
func FromReport(r sync.Report, err error) JSON {
	e := r.Exec
	j := JSON{
		Exit: sync.ExitCode(r, err), Uploaded: e.Uploaded, Downloaded: e.Downloaded, Merged: e.Merged,
		Deleted: e.Deleted + e.LocalDeleted, ReadOnly: e.ReadOnly, Partial: e.Partial,
		Conflicts: []Conflict{}, Projects: []Project{}, TrashBytes: r.TrashBytes, ProjectsError: r.ProjectsError,
		Message: sync.Message(r, err),
	}
	for _, c := range e.Conflicts {
		j.Conflicts = append(j.Conflicts, Conflict{c.Path, c.Copy, c.By})
	}
	if c := r.NeedsConfirm; c != nil {
		j.NeedsConfirm = &NeedsConfirm{c.Reason, c.Deletes, c.Limit, c.Held}
	}
	j.NotSynced = Summarise(r.NotSynced)
	for _, p := range r.Projects {
		j.Projects = append(j.Projects, Project{p.Path, p.Address})
	}
	if r.UpdateAvailable != "" {
		u := r.UpdateAvailable
		j.UpdateAvailable = &u
	}
	if r.TrashWarning != "" {
		w := r.TrashWarning
		j.TrashWarning = &w
	}
	return j
}

// Summarise counts not-synced paths by reason with a sample of at most 10.
func Summarise(list []classify.Skipped) NotSynced {
	ns := NotSynced{Counts: map[string]int{}, Sample: []Sample{}}
	for _, s := range list {
		ns.Counts[s.Reason]++
		if len(ns.Sample) < 10 {
			ns.Sample = append(ns.Sample, Sample{s.Path, s.Reason})
		}
	}
	return ns
}

// Marshal renders indented JSON.
func Marshal(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}
