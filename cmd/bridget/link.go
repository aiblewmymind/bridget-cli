package main

import (
	"bufio"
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
	"github.com/aiblewmymind/bridget-cli/internal/service"
	bsync "github.com/aiblewmymind/bridget-cli/internal/sync"
	"github.com/spf13/cobra"
)

const hookQuestion = "Ask the user: \"Start every session of your AIs that work in this folder, and its sub-folders, with your context loaded?\" If yes, run `bridget link --hook-only --yes-hook`."

func newLinkCmd() *cobra.Command {
	var server, as, releases string
	var takeover, noHook, yesHook, hookOnly, agent, noAgent, autoUpdate bool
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
			if agent && noAgent {
				return exitWith(1, "Pass --agent or --no-agent, not both.")
			}
			return runLink(cmd.Context(), w, args[0], args[1], linkOpts{server: server, as: as, releases: releases,
				takeover: takeover, noHook: noHook, yesHook: yesHook, agent: agent, noAgent: noAgent, autoUpdate: autoUpdate, in: cmd.InOrStdin()})
		},
	}
	cmd.Flags().StringVar(&server, "server", "", "your Amplifiers server, e.g. https://mcp.getamplifiers.com")
	cmd.Flags().StringVar(&as, "as", "", "your AI's name (shown to the user)")
	cmd.Flags().StringVar(&releases, "releases", "", "release base URL (set by the installer)")
	cmd.Flags().BoolVar(&takeover, "takeover", false, "take over a folder whose other computer is gone")
	cmd.Flags().BoolVar(&noHook, "no-hook", false, "don't ask about the session-start hook")
	cmd.Flags().BoolVar(&yesHook, "yes-hook", false, "install the session-start hook (the user said yes)")
	cmd.Flags().BoolVar(&hookOnly, "hook-only", false, "only install the session-start hook")
	cmd.Flags().BoolVar(&agent, "agent", false, "start the background app (the user said yes)")
	cmd.Flags().BoolVar(&noAgent, "no-agent", false, "don't start the background app (the user said not now)")
	cmd.Flags().BoolVar(&autoUpdate, "auto-update", false, "let the background app install updates itself (the user chose automatic updates)")
	return cmd
}

type linkOpts struct {
	server, as, releases      string
	takeover, noHook, yesHook bool
	agent, noAgent            bool      // the user's answer about the background app, if given
	autoUpdate                bool      // the user chose automatic updates
	in                        io.Reader // for the [y/N] question at a terminal
	keepAgent                 bool      // a same-folder relink with the app on: no answer keeps it on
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
	old, err := config.Load()
	relink := err == nil
	if relink {
		if !canon.Same(old.Folder, dir) {
			return exitWith(1, fmt.Sprintf("This computer already shares %s. Run `bridget unlink` first.", old.Folder))
		}
	} else if !errors.Is(err, config.ErrNotLinked) {
		return err
	}
	host, _ := os.Hostname()
	if len(host) > 64 {
		host = host[:64]
	}
	// The exchange comes first: a bad code leaves nothing behind, not even the old link's
	// release.
	body, err := api.Exchange(ctx, nil, o.server, code, host)
	if err != nil {
		return exitWith(1, err.Error())
	}
	ctxHost, token, err := creds.ParseExchange(body)
	if err != nil {
		return exitWith(1, err.Error())
	}
	keepAgent := false
	if relink {
		// After a successful exchange (which doesn't revoke the old pass) and before the new
		// credential replaces the old one, which the release must use. A running background
		// app is stopped first, so a pass it has in flight can't post after the release and
		// undo it; linkAgent starts it again unless the user now says no.
		keepAgent = stopAgentForRelink(w) || old.Agent == config.AgentOn
		releaseOldClaim(ctx, old)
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
	cfg := config.Config{Server: strings.TrimRight(o.server, "/"), ContextHost: ctxHost, Folder: dir, FolderID: id, Label: label, Releases: o.releases, Env: envOf(o.releases),
		// A same-folder relink keeps the user's automatic-updates choice.
		AutoUpdate: o.autoUpdate || (relink && old.AutoUpdate)}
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
	o.keepAgent = keepAgent
	linkAgent(ctx, w, cfg, o)
	if !o.yesHook && !o.noHook {
		fmt.Fprintln(w, hookQuestion)
	}
	if code2 != 0 && code2 != 3 {
		return exitWith(code2, "")
	}
	return nil
}

// linkAgent settles the background app after the first pass (D2: never without a yes). --agent
// installs it; --no-agent, a No at the [y/N] question, or a computer that can't run it records
// agent_off; with no answer and no terminal it prints agentQuestion for the AI to ask.
func linkAgent(ctx context.Context, w io.Writer, cfg config.Config, o linkOpts) {
	ok, reason := service.Supported()
	if !ok {
		recordAgentOff(ctx, cfg)
		fmt.Fprintln(w, unsupportedLine(reason))
		return
	}
	yes, no := o.agent, o.noAgent
	if !yes && !no && o.keepAgent {
		yes = true // the user already said yes for this folder; a relink doesn't ask again
	}
	if !yes && !no {
		if o.in == nil || !isTerminal(o.in) {
			fmt.Fprintln(w, agentQuestion())
			return
		}
		fmt.Fprint(w, agentPrompt)
		line, _ := bufio.NewReader(o.in).ReadString('\n')
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
			yes = true
		default:
			no = true
		}
	}
	if no {
		// A registration already here (an earlier yes) is removed, so "off" is true.
		if installed, _, err := service.Status(); err == nil && installed {
			if err := service.Uninstall(); err != nil {
				fmt.Fprintf(w, "Couldn't remove the background app: %v\n", err)
			}
		}
		recordAgentOff(ctx, cfg)
		fmt.Fprintln(w, "The background app stays off. To turn it on later, run `bridget agent install`.")
		return
	}
	if err := installAgent(ctx, w, cfg); err != nil {
		var e *exitErr
		if errors.As(err, &e) && e.msg != "" {
			fmt.Fprintln(w, e.msg)
		} else {
			fmt.Fprintln(w, err.Error())
		}
	}
}

// stopAgentForRelink removes a background app registered for the old link, before the release,
// and reports whether there was one. Best effort: a failed removal is said and the relink goes
// on.
func stopAgentForRelink(w io.Writer) bool {
	if ok, _ := service.Supported(); !ok {
		return false
	}
	installed, _, err := service.Status()
	if err != nil || !installed {
		return false
	}
	if err := service.Uninstall(); err != nil {
		fmt.Fprintf(w, "Couldn't stop the background app before relinking: %v\n", err)
	}
	return true
}

// releaseOldClaim: relinking the same folder without `bridget unlink` first tells the server,
// with the old credential, that the old link is gone ({unlinked: true}), so its claim counts
// as free and the new link's pass isn't refused as claim_held. runLink calls it
// after a successful exchange and before the new credential is saved, so a bad code
// releases nothing. Best effort, within healthTimeout; with no old credential there is
// nothing to release.
func releaseOldClaim(ctx context.Context, cfg config.Config) {
	if cfg.Server == "" || cfg.FolderID == "" {
		return
	}
	tok, err := creds.Load(cfg.ContextHost)
	if err != nil {
		return
	}
	hctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	_ = api.New(cfg.Server, tok, cfg.Label, nil).Health(hctx, cfg.FolderID, api.HealthBody{Unlinked: true})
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
