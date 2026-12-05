package main

import (
	"fmt"
	"runtime"

	"github.com/aiblewmymind/bridget-cli/internal/version"
	"github.com/spf13/cobra"
)

func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:           "bridget",
		Short:         "Keep one folder on this computer in step with your shared context",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(newVersionCmd())
	addCommands(root)
	return root
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the Bridget version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			fmt.Fprintf(cmd.OutOrStdout(), "bridget %s %s/%s\n", version.Version, runtime.GOOS, runtime.GOARCH)
			return nil
		},
	}
}
