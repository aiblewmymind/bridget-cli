package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/install"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
	"github.com/aiblewmymind/bridget-cli/internal/release"
	"github.com/aiblewmymind/bridget-cli/internal/verifyver"
	"github.com/aiblewmymind/bridget-cli/internal/version"
	"github.com/spf13/cobra"
)

var newReleaseClient = func() *release.Client { return &release.Client{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH} }

func newUpdateCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "update",
		Short: "Install the newest Bridget (signature-checked)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			w := cmd.OutOrStdout()
			cfg, err := config.Load()
			if errors.Is(err, config.ErrNotLinked) {
				return exitWith(8, "")
			}
			if err != nil {
				return err
			}
			if cfg.Releases == "" || cfg.Env == "" {
				return exitWith(1, "This computer doesn't know where Bridget releases are; run Bridget setup again.")
			}
			rc := newReleaseClient()
			latest, err := rc.Latest(cmd.Context(), cfg.Releases)
			if err != nil {
				return exitWith(5, release.ErrCheck.Error())
			}
			if !verifyver.Newer(latest, version.Version) {
				fmt.Fprintln(w, "You already have the latest Bridget.")
				return nil
			}
			tmp := filepath.Join(paths.Bin(), "bridget.new"+exeSuffix())
			if err := rc.Fetch(cmd.Context(), cfg.Server, cfg.Releases, latest, cfg.Env, installedVersion(), tmp); err != nil {
				if errors.Is(err, release.ErrCheck) {
					return exitWith(5, release.ErrCheck.Error())
				}
				return exitWith(1, "The update wasn't installed: "+err.Error())
			}
			if err := release.Install(tmp, runtime.GOOS); err != nil {
				return exitWith(1, "The update wasn't installed: "+err.Error())
			}
			_ = install.Skill()
			if cfg.Folder != "" {
				_ = install.AgentsBlock(cfg.Folder, cfg.FolderID)
			}
			cfg.UpdateAvailable = ""
			_ = config.Save(cfg)
			fmt.Fprintf(w, "Bridget is now %s.\n", latest)
			return nil
		},
	}
}

func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

// installedVersion is this binary's version, or "" for a dev build (first-install rules).
func installedVersion() string {
	if strings.Contains(version.Version, "-") {
		return ""
	}
	return version.Version
}

func init() {
	updateCheckFor = func(cfg config.Config) func(ctx context.Context) (string, error) {
		if cfg.Releases == "" {
			return nil
		}
		return func(ctx context.Context) (string, error) {
			v, err := newReleaseClient().Latest(ctx, cfg.Releases)
			if err != nil || !verifyver.Newer(v, version.Version) {
				return "", err
			}
			return v, nil
		}
	}
}
