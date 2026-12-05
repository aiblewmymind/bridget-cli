package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/canon"
	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/creds"
	"github.com/aiblewmymind/bridget-cli/internal/fsutil"
	"github.com/aiblewmymind/bridget-cli/internal/install"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
	"github.com/aiblewmymind/bridget-cli/internal/scan"
	bsync "github.com/aiblewmymind/bridget-cli/internal/sync"
	"github.com/spf13/cobra"
)

const hookQuestion = "Ask the user: \"Start every session of your AIs that work in this folder, and its sub-folders, with your context loaded?\" If yes, run `bridget link --hook-only --yes-hook`."

func newLinkCmd() *cobra.Command {
	var server, as, releases string
	var takeover, noHook, yesHook, hookOnly bool
	cmd := &cobra.Command{
		Use:   "link <code> <folder>",
		Short: "Make a folder on this computer your shared context",
		Args: func(cmd *cobra.Command, args []string) error {
			if hookOnly {
				return cobra.NoArgs(cmd, args)
			}
			return cobra.ExactArgs(2)(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			w := cmd.OutOrStdout()
			if hookOnly {
				if !yesHook {
					return exitWith(1, "--hook-only needs --yes-hook (after the user said yes)")
				}
				return installHooks(w)
			}
			return runLink(cmd.Context(), w, args[0], args[1], linkOpts{server, as, releases, takeover, noHook, yesHook})
		},
	}
	cmd.Flags().StringVar(&server, "server", "", "your Amplifiers server, e.g. https://mcp.getamplifiers.com")
	cmd.Flags().StringVar(&as, "as", "", "your AI's name (shown to the user)")
	cmd.Flags().StringVar(&releases, "releases", "", "release base URL (set by the installer)")
	cmd.Flags().BoolVar(&takeover, "takeover", false, "take over a folder whose other computer is gone")
	cmd.Flags().BoolVar(&noHook, "no-hook", false, "don't ask about the session-start hook")
	cmd.Flags().BoolVar(&yesHook, "yes-hook", false, "install the session-start hook (the user said yes)")
	cmd.Flags().BoolVar(&hookOnly, "hook-only", false, "only install the session-start hook")
	return cmd
}

type linkOpts struct {
	server, as, releases      string
	takeover, noHook, yesHook bool
}

func randomID() string {
	var b [24]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:]) // 32 chars [A-Za-z0-9_-]
}

func envOf(releases string) string {
	switch {
	case strings.HasSuffix(releases, "/prod/"):
		return "prod"
	case strings.HasSuffix(releases, "/dev/"):
		return "dev"
	}
	return ""
}

func runLink(ctx context.Context, w io.Writer, code, folder string, o linkOpts) error {
	if o.server == "" {
		return exitWith(1, "link needs --server (the installer passes it).")
	}
	fi, err := os.Stat(folder)
	if err != nil || !fi.IsDir() {
		return exitWith(1, fmt.Sprintf("%s isn't a folder on this computer.", folder))
	}
	dir, err := canon.Path(folder)
	if err != nil {
		return err
	}
	if cfg, err := config.Load(); err == nil {
		if !canon.Same(cfg.Folder, dir) {
			return exitWith(1, fmt.Sprintf("This computer already shares %s. Run `bridget unlink` first.", cfg.Folder))
		}
	} else if !errors.Is(err, config.ErrNotLinked) {
		return err
	}
	host, _ := os.Hostname()
	if len(host) > 64 {
		host = host[:64]
	}
	// The exchange comes first: a bad code leaves nothing behind.
	body, err := api.Exchange(ctx, nil, o.server, code, host)
	if err != nil {
		return exitWith(1, err.Error())
	}
	ctxHost, token, err := creds.ParseExchange(body)
	if err != nil {
		return exitWith(1, err.Error())
	}
	if err := creds.Save(ctxHost, token); err != nil {
		return err
	}
	idPath := filepath.Join(dir, scan.FolderIDFile)
	idBytes, err := os.ReadFile(idPath)
	id := strings.TrimSpace(string(idBytes))
	if err != nil || len(id) < 16 {
		id = randomID()
		if err := fsutil.WriteAtomic(idPath, []byte(id+"\n"), 0o644); err != nil {
			return err
		}
	}
	label := o.as
	if label == "" {
		label = "Folder"
	}
	cfg := config.Config{Server: strings.TrimRight(o.server, "/"), ContextHost: ctxHost, Folder: dir, FolderID: id, Label: label, Releases: o.releases, Env: envOf(o.releases)}
	if err := config.Save(cfg); err != nil {
		return err
	}
	c := api.New(cfg.Server, token, label, nil)
	if o.takeover {
		if _, err := c.FolderClaim(ctx, id, true); err != nil {
			if _, _, _, held := api.IsClaimHeld(err); held {
				return exitWith(5, "That folder's other computer has synced it recently, so it can't be taken over yet.")
			}
		}
	}
	rep, perr := bsync.Pass(ctx, bsync.Options{Config: cfg, Label: label, Client: c, LockWait: 30 * time.Second})
	code2 := bsync.ExitCode(rep, perr)
	// Installs.
	if err := install.Skill(); err != nil {
		fmt.Fprintf(w, "Couldn't install the Bridget skill: %v\n", err)
	} else if install.HaveAntigravity() {
		// Skill wrote the Antigravity skill: record it so a sync never installs it again.
		if cur, err := config.Load(); err == nil && !cur.AntigravitySkillOffered {
			cur.AntigravitySkillOffered = true
			_ = config.Save(cur)
		}
	}
	if err := install.AgentsBlock(dir, id); err != nil {
		fmt.Fprintf(w, "Couldn't update AGENTS.md: %v\n", err)
	}
	if o.yesHook {
		_ = installHooks(w)
	}
	if oldSync() {
		fmt.Fprintln(w, "This folder used the old sync commands. From now on use `bridget sync`; stop running the old commands.")
	}
	switch code2 {
	case 0, 3:
		e := rep.Exec
		fmt.Fprintf(w, "This folder is now your shared context. %s arrived, %s added to it. From now on every session here starts up to date.\n",
			plural(e.Downloaded, "file", "files"), pluralOf(e.Uploaded))
		if rep.NeedsConfirm != nil && rep.NeedsConfirm.Reason == "recovery" {
			fmt.Fprintf(w, "%s in this folder aren't shared yet. Ask the user whether to add them; if yes, run `bridget sync --accept-local`.\n", plural(rep.NeedsConfirm.Held, "file", "files"))
		} else if code2 == 3 {
			fmt.Fprintln(w, bsync.Message(rep, perr))
		}
	default:
		fmt.Fprintln(w, bsync.Message(rep, perr))
	}
	if !o.yesHook && !o.noHook {
		fmt.Fprintln(w, hookQuestion)
	}
	if code2 != 0 && code2 != 3 {
		return exitWith(code2, "")
	}
	return nil
}

func pluralOf(n int) string {
	if n == 1 {
		return "1 of yours was"
	}
	return fmt.Sprintf("%d of yours were", n)
}

// installHooks adds the session-start hook for every AI on this computer that has one. It
// names only the AIs whose hook is in place, and still prints the manual edit for any file it
// left untouched.
func installHooks(w io.Writer) error {
	added, err := install.InstallHooksAdded()
	if len(added) > 0 {
		fmt.Fprintf(w, "New sessions of %s in this folder and its sub-folders now start with your context loaded.\n", joinNames(added))
	}
	if err == nil {
		return nil
	}
	for _, e := range unjoin(err) {
		var me *install.ManualEdit
		if errors.As(e, &me) {
			fmt.Fprintln(w, me.Error())
			continue
		}
		fmt.Fprintf(w, "Couldn't add the session-start hook: %v\n", e)
	}
	return nil
}

// unjoin splits an errors.Join result into its errors.
func unjoin(err error) []error {
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		return j.Unwrap()
	}
	return []error{err}
}

// joinNames is "A", "A and B", "A, B and C".
func joinNames(n []string) string {
	if len(n) <= 1 {
		return strings.Join(n, "")
	}
	return strings.Join(n[:len(n)-1], ", ") + " and " + n[len(n)-1]
}

// oldSync reports a Plan 1 clone on this computer (~/.amplifiers/repos/…).
func oldSync() bool {
	entries, err := os.ReadDir(filepath.Join(paths.Root(), "repos"))
	return err == nil && len(entries) > 0
}
