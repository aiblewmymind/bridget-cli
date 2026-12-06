package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/out"
	"github.com/aiblewmymind/bridget-cli/internal/service"
	bsync "github.com/aiblewmymind/bridget-cli/internal/sync"
	"github.com/aiblewmymind/bridget-cli/internal/version"
	"github.com/spf13/cobra"
)

func newStatusCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show what's linked and what a sync would do (changes nothing)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, c, err := clientFor("")
			if errors.Is(err, config.ErrNotLinked) {
				fmt.Fprintln(cmd.OutOrStdout(), "Bridget isn't set up on this computer.")
				return exitWith(8, "")
			}
			signedOut := errors.Is(err, errSignedOut)
			if err != nil && !signedOut {
				return err
			}
			r, err := bsync.Status(cmd.Context(), bsync.Options{Config: cfg, Client: c})
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			agentInstalled, agentRunning, _ := service.Status()
			if asJSON {
				p := r.Plan
				fmt.Fprintln(w, out.Marshal(map[string]any{
					"folder": cfg.Folder, "server": cfg.Server, "version": version.Version,
					"signed_out": signedOut || r.SignedOut, "offline": r.Offline,
					"pending":   map[string]int{"send": len(p.TextUploads) + len(p.DocUploads) + len(p.TextDeletes) + len(p.DocDeletes), "receive": len(p.Downloads) + len(p.LocalDeletes)},
					"conflicts": r.Conflicts, "held": r.Held, "not_synced": out.Summarise(r.NotSynced),
					"projects": r.Projects, "projects_omitted": r.ProjectsOmitted, "trash_bytes": r.TrashBytes,
					"trash_warning": r.TrashWarning, "update_available": cfg.UpdateAvailable,
					"agent": map[string]any{"choice": cfg.Agent, "installed": agentInstalled, "running": agentRunning},
				}))
				return nil
			}
			printf(w, "Linked folder: %s\nShared context: %s\n", cfg.Folder, cfg.Server)
			switch {
			case signedOut || r.SignedOut:
				printf(w, "This computer is signed out. Run Bridget setup again.\n")
			case r.Offline:
				printf(w, "Your shared context can't be reached just now.\n")
			default:
				p := r.Plan
				printf(w, "Waiting to send: %s. Waiting to receive: %s.\n", plural(len(p.TextUploads)+len(p.DocUploads)+len(p.TextDeletes)+len(p.DocDeletes), "change", "changes"), plural(len(p.Downloads)+len(p.LocalDeletes), "change", "changes"))
			}
			for _, cf := range r.Conflicts {
				printf(w, "Conflict: %s (the other version is %s)\n", cf.Path, cf.Reason)
			}
			for _, h := range r.Held {
				printf(w, "Not shared yet (waiting for a yes): %s\n", h)
			}
			for _, s := range r.NotSynced {
				printf(w, "Not synced: %s (%s)\n", s.Path, reasonWords(s.Reason))
			}
			for _, pr := range r.Projects {
				addr := "no online address"
				if pr.Address != nil {
					addr = *pr.Address
				}
				printf(w, "Code project: %s · %s\n", pr.Path, addr)
				if n := r.InProject[pr.Path]; n > 0 {
					printf(w, "  %s sit inside the code project `%s` and aren't synced to this folder.\n", plural(n, "shared file", "shared files"), pr.Path)
				}
			}
			for _, d := range r.ProjectsOmitted {
				printf(w, "Code project (not listed, over 100): %s\n", d)
			}
			printf(w, "%s\n", agentLine(cfg.Agent, agentInstalled, agentRunning))
			printf(w, "Safety copies: %s\n", humanBytes(r.TrashBytes))
			if r.TrashWarning != "" {
				printf(w, "%s\n", r.TrashWarning)
			}
			printf(w, "Bridget %s%s\n", version.Version, strings.TrimSpace(func() string {
				if cfg.UpdateAvailable != "" {
					return " (" + cfg.UpdateAvailable + " available)"
				}
				return ""
			}()))
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "machine-readable output")
	return cmd
}

// agentLine is the background app's state in one line for `bridget status`.
func agentLine(choice string, installed, running bool) string {
	switch {
	case installed && running:
		return "Background app: on and running (keeps this folder in sync within about a minute)."
	case installed:
		return "Background app: installed, not running right now."
	case choice == config.AgentOff:
		return "Background app: off. To turn it on, run `bridget agent install`."
	}
	return "Background app: not installed. To turn it on, run `bridget agent install`."
}
