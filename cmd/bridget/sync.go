package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/install"
	"github.com/aiblewmymind/bridget-cli/internal/out"
	bsync "github.com/aiblewmymind/bridget-cli/internal/sync"
	"github.com/spf13/cobra"
)

func newSyncCmd() *cobra.Command {
	var as string
	var allowDeletes, acceptLocal, asJSON, quiet bool
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Bring this folder and your shared context up to date",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			rep, err := runSync(cmd.Context(), as, allowDeletes, acceptLocal, time.Time{}, 30*time.Second)
			code := bsync.ExitCode(rep, err)
			if asJSON {
				fmt.Fprintln(cmd.OutOrStdout(), out.Marshal(out.FromReport(rep, err)))
			} else if !quiet || code != 0 {
				fmt.Fprintln(cmd.OutOrStdout(), bsync.Message(rep, err))
				if rep.UpdateAvailable != "" && code != 7 { // 7 already says to update
					fmt.Fprintf(cmd.OutOrStdout(), "Bridget %s is available; run `bridget update`.\n", rep.UpdateAvailable)
				}
				if rep.TrashWarning != "" {
					fmt.Fprintln(cmd.OutOrStdout(), rep.TrashWarning)
				}
			}
			if code != 0 {
				return exitWith(code, "")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&as, "as", "", "your AI's name (shown to the user)")
	cmd.Flags().BoolVar(&allowDeletes, "allow-deletes", false, "allow a sync that deletes many files (after the user agreed)")
	cmd.Flags().BoolVar(&acceptLocal, "accept-local", false, "add this folder's files that aren't shared yet (after the user agreed)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "machine-readable output")
	cmd.Flags().BoolVar(&quiet, "quiet", false, "print nothing when all is well")
	return cmd
}

// runSync builds the client and runs one pass; not-linked and signed-out map to their codes.
func runSync(ctx context.Context, label string, allowDeletes, acceptLocal bool, deadline time.Time, lockWait time.Duration) (bsync.Report, error) {
	if label == "" {
		label = "Folder"
	}
	cfg, c, err := clientFor(label)
	if errors.Is(err, config.ErrNotLinked) {
		return bsync.Report{}, err
	}
	if errors.Is(err, errSignedOut) {
		return bsync.Report{SignedOut: true}, nil
	}
	if err != nil {
		return bsync.Report{}, err
	}
	if fi, serr := os.Stat(cfg.Folder); serr != nil || !fi.IsDir() {
		return bsync.Report{}, fmt.Errorf("the linked folder %s is missing", cfg.Folder)
	}
	cfg = refreshInstalls(cfg, cfg.Folder) // best effort; a failure never stops the sync
	return bsync.Pass(ctx, bsync.Options{Config: cfg, Label: label, AllowDeletes: allowDeletes, AcceptLocal: acceptLocal, Deadline: deadline, Client: c, LockWait: lockWait, UpdateCheck: updateCheckFor(cfg)})
}

// refreshInstalls brings installed copies up to this program's version (install.Refresh) and,
// once, installs the Antigravity skill: `bridget update` runs in the old program, so a user who
// had Antigravity before this version would otherwise never get it. The config flag makes it
// one-time, so a user who removed the skill doesn't get it back. The hook stays consent-only
// (`bridget link --hook-only --yes-hook`). Best effort: errors never stop the caller.
func refreshInstalls(cfg config.Config, folder string) config.Config {
	_ = install.Refresh(folder, cfg.FolderID, cfg.ExtraSkillDirs)
	if !cfg.AntigravitySkillOffered && install.HaveAntigravity() && install.AntigravitySkill() == nil {
		cfg.AntigravitySkillOffered = true
		_ = config.Save(cfg)
	}
	return cfg
}
