package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/agent"
	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/install"
	"github.com/aiblewmymind/bridget-cli/internal/release"
	"github.com/aiblewmymind/bridget-cli/internal/service"
	"github.com/aiblewmymind/bridget-cli/internal/verifyver"
	"github.com/aiblewmymind/bridget-cli/internal/version"
	"github.com/spf13/cobra"
)

var newReleaseClient = func() *release.Client { return &release.Client{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH} }

// restartLine says how to restart the background app when `bridget update` couldn't.
const restartLine = "The background app keeps running the old version until it restarts: log out and back in, or run `bridget agent install`."

// updateNow is the clock `bridget update` records the update with (tests replace it).
var updateNow = time.Now

func newUpdateCmd() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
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
			rec, err := agent.LoadUpdateRecord()
			if err != nil {
				return exitWith(1, "Couldn't read Bridget's update record: "+err.Error())
			}
			// A8: a version that stopped working here and was rolled back isn't installed
			// again unless the user insists.
			if rec.BadVersion != "" && !verifyver.Newer(latest, rec.BadVersion) && !force {
				return exitWith(1, fmt.Sprintf("Bridget %s stopped working on this computer and was rolled back, so it isn't installed again. A fixed version will follow; to install %s anyway, run `bridget update --force`.", rec.BadVersion, latest))
			}
			if err := rc.Apply(cmd.Context(), cfg.Server, cfg.Releases, latest, cfg.Env, installedVersion()); err != nil {
				switch {
				case errors.Is(err, release.ErrCheck):
					return exitWith(5, release.ErrCheck.Error())
				case errors.Is(err, release.ErrBusy):
					return exitWith(1, "Another Bridget update is running; try again in a minute.")
				}
				return exitWith(1, "The update wasn't installed: "+err.Error())
			}
			// A8: arm the crash guard for the new version, as the background app's own update
			// does: a version that keeps stopping right after this update is rolled back.
			if force && rec.BadVersion != "" && !verifyver.Newer(latest, rec.BadVersion) {
				rec.BadVersion = ""
			}
			rec.Version, rec.Updated, rec.Started = latest, updateNow().UTC(), nil
			if err := agent.SaveUpdateRecord(rec); err != nil {
				fmt.Fprintf(w, "Couldn't record the update (%v); a broken update won't be rolled back automatically.\n", err)
			}
			afterUpdate(cfg)
			fmt.Fprintf(w, "Bridget is now %s.\n", latest)
			restartAgent(w)
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "install even a version that stopped working here and was rolled back")
	return cmd
}

// restartAgent restarts an installed background app so it runs the new binary. A failed
// restart doesn't fail the update: it prints how to restart, and the app's own hourly
// executable check restarts it too.
func restartAgent(w io.Writer) {
	installed, _, err := service.Status()
	if err != nil {
		fmt.Fprintln(w, restartLine) // can't tell whether it runs: say how, just in case
		return
	}
	if !installed {
		return
	}
	if err := service.Restart(); err != nil {
		fmt.Fprintln(w, restartLine)
	}
}

// afterUpdate is the follow-up to an installed update, for `bridget update` and the
// background app alike: the skill, the AGENTS.md block, and no more update notice.
func afterUpdate(cfg config.Config) {
	_ = install.Skill()
	if cfg.Folder != "" {
		_ = install.AgentsBlock(cfg.Folder, cfg.FolderID)
	}
	if cur, err := config.Load(); err == nil {
		cfg = cur
	}
	cfg.UpdateAvailable = ""
	_ = config.Save(cfg)
}

// newAgentUpdater is the background app's self-update, on the same fetch, verify, staged
// check, bridget.prev and install path as `bridget update` (release.Client.Apply).
var newAgentUpdater = func() *agent.Updater {
	return &agent.Updater{
		Release:      newReleaseClient(),
		Current:      version.Version,
		Installed:    installedVersion(),
		Restore:      func() error { return release.RestorePrevious(runtime.GOOS) },
		Running:      runningInstalled,
		AfterInstall: afterUpdate,
	}
}

// runningInstalled reports whether this process is ~/.amplifiers/bin/bridget, the binary an
// update replaces.
func runningInstalled() bool {
	exe, err := service.Exe()
	if err != nil {
		return false
	}
	a, err := os.Stat(exe)
	if err != nil {
		return false
	}
	b, err := os.Stat(release.Installed(runtime.GOOS))
	return err == nil && os.SameFile(a, b)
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
