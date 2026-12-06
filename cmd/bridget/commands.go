package main

import (
	"context"

	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/release"
	"github.com/spf13/cobra"
)

// addCommands registers the commands.
func addCommands(root *cobra.Command) {
	root.AddCommand(newSyncCmd(), newStatusCmd(), newLinkCmd(), newUnlinkCmd(), newBriefCmd(), newClaimCmd(), newRestoreCmd(), newUpdateCmd(), newHookCmd(), newSkillCmd(), newAgentCmd())
}

// updateCheckFor returns the periodic update check for sync (set in update.go).
var updateCheckFor = func(cfg config.Config) func(ctx context.Context) (string, error) { return nil }

// cleanupOldBinary removes a bridget.old.exe left by a Windows update.
func cleanupOldBinary() { release.CleanupOld() }
