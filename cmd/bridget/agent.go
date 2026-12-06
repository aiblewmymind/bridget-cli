package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/agent"
	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/creds"
	"github.com/aiblewmymind/bridget-cli/internal/service"
	bsync "github.com/aiblewmymind/bridget-cli/internal/sync"
	"github.com/aiblewmymind/bridget-cli/internal/version"
	"github.com/spf13/cobra"
)

// repoURL is the public source of the CLI.
const repoURL = "https://github.com/aiblewmymind/bridget-cli"

// healthTimeout bounds the best-effort health posts made by link, unlink and agent uninstall.
const healthTimeout = 5 * time.Second

// fallbackLine says how the folder syncs without the background app.
const fallbackLine = "This folder still syncs when an AI opens it, and when you run `bridget sync`."

// sourceURL is this binary's source: the release tag, or the repository for a dev build.
func sourceURL() string {
	v := version.Version
	if v == "" || strings.HasPrefix(v, "0.0.0") || strings.Contains(v, "dev") || strings.Contains(v, "SNAPSHOT") {
		return repoURL
	}
	return repoURL + "/tree/v" + strings.TrimPrefix(v, "v")
}

// agentQuestion is printed for an AI when link had neither --agent nor --no-agent and no one
// is at a terminal to ask (D2: nothing installs without the user's yes).
func agentQuestion() string {
	return "Ask the user: Bridget can also run a small background app that keeps this folder in sync within about a minute, even with your AI apps closed. It's not required. If yes, run `bridget agent install`. If not now, run `bridget agent uninstall` (records that they chose not to, so nothing nags). To check its code first, read " + sourceURL() + "."
}

// agentPrompt is the interactive question (link at a terminal); the default is No.
const agentPrompt = "Bridget can also run a small background app that keeps this folder in sync within about a minute, even with your AI apps closed. It's not required. Turn it on? [y/N] "

func unsupportedLine(reason string) string {
	return fmt.Sprintf("Background sync can't run on this computer (%s). %s", reason, fallbackLine)
}

func newAgentCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "agent",
		Short: "The optional background app that keeps the folder in sync",
	}
	cmd.AddCommand(newAgentInstallCmd(), newAgentUninstallCmd(), newAgentStatusCmd(), newAgentRunCmd(), newAgentAutoUpdateCmd())
	return cmd
}

// newAgentRunCmd is the process the OS starts: the background loop (internal/agent). Its
// first act is detachConsole. Exit codes follow the restart contract: 0 stays
// stopped (the loop removed the registration first), ExitRestart (75) is started again.
func newAgentRunCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "run",
		Short:  "Run the background app (the operating system starts this)",
		Args:   cobra.NoArgs,
		Hidden: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			detachConsole()
			service.MarkInsideAgent()
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			lg := agent.OpenLog(agent.LogPath())
			defer lg.Close()
			u := newAgentUpdater()
			if rolledBack(ctx, u, lg) {
				return exitWith(agent.ExitRestart, "")
			}
			return agentExit(agent.Run(ctx, agentDeps(lg, u)), lg)
		},
	}
}

// agentExit maps the loop's end to the restart contract.
func agentExit(err error, lg *agent.Log) error {
	switch {
	case errors.Is(err, agent.ErrRestart):
		return exitWith(agent.ExitRestart, "")
	case err == nil, errors.Is(err, context.Canceled):
		return nil // stopped on purpose, or told to stop by the OS
	}
	lg.Printf("stopped: %v", err)
	return exitWith(1, "")
}

// agentLabel is the label background passes send: the change came from the folder.
const agentLabel = "Folder"

// rolledBack records this start (the crash-loop guard). When it rolled a freshly installed
// version back, it reports update_failed{version, "crashed after update"} (best effort) and
// returns true: the caller exits ExitRestart so the restored binary starts. On Windows the
// task's one-minute repetition starts it.
func rolledBack(ctx context.Context, u *agent.Updater, lg *agent.Log) bool {
	bad, err := u.RecordStart()
	if err != nil {
		lg.Printf("crash-loop guard: %v", err)
	}
	if bad == "" {
		return false
	}
	lg.Printf("Bridget %s stopped %d times within %s of its update; went back to the previous version", bad, agent.CrashStarts, agent.CrashWindow)
	cfg, c, err := agentClient()
	if err != nil {
		lg.Printf("health: not delivered (%v)", err)
		return true
	}
	hctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	err = c.Health(hctx, cfg.FolderID, api.HealthBody{Conditions: &api.Conditions{
		UpdateFailed: &api.UpdateFailed{Version: bad, ReasonCode: api.UpdateFailedCrashed, Reason: agent.CrashReason},
	}})
	_ = service.SaveLastHealth(service.LastHealth{At: time.Now().UTC(), Status: "update_failed", Sent: err == nil})
	if err != nil {
		lg.Printf("health: not delivered (%v)", err)
	}
	return true
}

// agentClient builds the client for one call, so a fresh credential or relink is picked up
// without a restart. Only a missing credential (creds.ErrNoCredential) means signed out; any
// other credential error (a read that failed) is transient and is returned as is, so the
// loop backs off instead of removing itself.
func agentClient() (config.Config, *api.Client, error) {
	cfg, err := config.Load()
	if err != nil {
		return cfg, nil, err
	}
	tok, err := creds.Load(cfg.ContextHost)
	if errors.Is(err, creds.ErrNoCredential) {
		return cfg, nil, errAgentSignedOut
	}
	if err != nil {
		return cfg, nil, fmt.Errorf("couldn't read the credential: %w", err)
	}
	return cfg, api.New(cfg.Server, tok, agentLabel, nil), nil
}

// errAgentSignedOut is a missing credential, shaped like the server's 401 signed_out so the
// loop's one signed-out rule (api.IsSignedOut) covers it.
var errAgentSignedOut = &api.Error{Status: 401, Code: "signed_out"}

// agentDeps wires the loop to this computer.
func agentDeps(lg *agent.Log, u *agent.Updater) agent.Deps {
	return agent.Deps{
		Log: lg,
		Changes: func(ctx context.Context, folderID string) (api.ChangesResp, error) {
			_, c, err := agentClient()
			if err != nil {
				return api.ChangesResp{}, err
			}
			return c.Changes(ctx, folderID)
		},
		Health: func(ctx context.Context, folderID string, body api.HealthBody) error {
			_, c, err := agentClient()
			if err != nil {
				return err
			}
			hctx, cancel := context.WithTimeout(ctx, healthTimeout)
			defer cancel()
			return c.Health(hctx, folderID, body)
		},
		Pass: func(ctx context.Context) (bsync.Report, error) {
			cfg, c, err := agentClient()
			if errors.Is(err, errAgentSignedOut) {
				return bsync.Report{SignedOut: true}, nil
			}
			if err != nil {
				return bsync.Report{}, err
			}
			return bsync.Pass(ctx, bsync.Options{Config: cfg, Label: agentLabel, Client: c, LockWait: agent.LockWait, Background: true})
		},
		// The loop checks every agent.UpdateEvery; it calls InstallUpdate only when the user chose automatic
		// updates (config.AutoUpdate, read every tick), and otherwise reports update_available.
		CheckUpdate:   u.Check,
		InstallUpdate: u.Install,
		PassOK:        u.PassOK,
		Uninstall:     service.Uninstall,
	}
}

func newAgentInstallCmd() *cobra.Command {
	var autoUpdate bool
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Start the background app now and at every login (the user said yes)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if errors.Is(err, config.ErrNotLinked) {
				return exitWith(8, notLinkedLine)
			}
			if err != nil {
				return err
			}
			if autoUpdate {
				if err := setAutoUpdate(true); err != nil {
					return err
				}
			}
			return installAgent(cmd.Context(), cmd.OutOrStdout(), cfg)
		},
	}
	cmd.Flags().BoolVar(&autoUpdate, "auto-update", false, "let the background app install updates itself (the user chose automatic updates)")
	return cmd
}

const notLinkedLine = "Bridget isn't set up on this computer. Run `bridget link` first."

// autoUpdateWords is the line `agent auto-update` prints for each choice.
var autoUpdateWords = map[bool]string{
	true:  "Automatic updates are on: the background app installs new Bridget versions itself, after checking their signature.",
	false: "Automatic updates are off: when a new Bridget version is out, your AI tells you and you choose when to run `bridget update`.",
}

// newAgentAutoUpdateCmd is `bridget agent auto-update on|off` (D4 revised): whether the
// background app installs updates itself. Off is the default.
func newAgentAutoUpdateCmd() *cobra.Command {
	return &cobra.Command{
		Use:       "auto-update on|off",
		Short:     "Choose whether the background app installs Bridget updates itself",
		Args:      cobra.ExactArgs(1),
		ValidArgs: []string{"on", "off"},
		RunE: func(cmd *cobra.Command, args []string) error {
			var on bool
			switch strings.ToLower(args[0]) {
			case "on":
				on = true
			case "off":
			default:
				return exitWith(1, "Use `bridget agent auto-update on` or `bridget agent auto-update off`.")
			}
			if _, err := config.Load(); errors.Is(err, config.ErrNotLinked) {
				return exitWith(8, notLinkedLine)
			} else if err != nil {
				return err
			}
			if err := setAutoUpdate(on); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), autoUpdateWords[on])
			return nil
		},
	}
}

// setAutoUpdate saves the choice; the running background app reads it on its next tick.
func setAutoUpdate(on bool) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	cfg.AutoUpdate = on
	return config.Save(cfg)
}

// installAgent registers the background app for this OS and records the answer. On a computer
// that can't run it, it says why, records agent_off (so no health line nags) and fails.
func installAgent(ctx context.Context, w io.Writer, cfg config.Config) error {
	if ok, reason := service.Supported(); !ok {
		recordAgentOff(ctx, cfg)
		return exitWith(1, unsupportedLine(reason))
	}
	exe, err := service.Exe()
	if err != nil {
		return exitWith(1, "Couldn't find the Bridget program: "+err.Error())
	}
	if err := service.Install(exe); err != nil {
		return exitWith(1, fmt.Sprintf("Couldn't start the background app: %v. %s", err, fallbackLine))
	}
	if cur, err := config.Load(); err == nil {
		cfg = cur
	}
	cfg.Agent = config.AgentOn
	if err := config.Save(cfg); err != nil {
		return err
	}
	if !agentRunning() {
		fmt.Fprintf(w, "Bridget's background app is installed, but it isn't running yet as far as Bridget can tell. Run `bridget agent status` in a minute to check; if it still isn't running, run `bridget agent install` again. %s\n", fallbackLine)
		return nil
	}
	fmt.Fprintf(w, "Bridget's background app is on: it keeps %s in sync within about a minute, and starts when you log in. To stop it, run `bridget agent uninstall`.\n", cfg.Folder)
	return nil
}

// agentRunning checks, for a few seconds after an install, that the OS reports the app running.
// The app can take a moment to start, so it asks up to runningChecks times, runningWait apart.
func agentRunning() bool {
	for i := 0; i < runningChecks; i++ {
		if _, running, err := service.Status(); err == nil && running {
			return true
		}
		if i < runningChecks-1 {
			service.Sleep(runningWait)
		}
	}
	return false
}

const (
	runningChecks = 5
	runningWait   = time.Second
)

// recordAgentOff saves Agent = "off" and tells the server (agent_off), best effort.
func recordAgentOff(ctx context.Context, cfg config.Config) {
	if cur, err := config.Load(); err == nil {
		cfg = cur
	}
	cfg.Agent = config.AgentOff
	_ = config.Save(cfg)
	_ = postHealth(ctx, cfg, api.HealthBody{AgentOff: true}, "agent_off")
}

// postHealth sends one health report for the linked folder within healthTimeout and records
// it as the last health. Callers treat failure as best effort.
func postHealth(ctx context.Context, cfg config.Config, body api.HealthBody, status string) error {
	_, c, err := clientFor("")
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	err = c.Health(ctx, cfg.FolderID, body)
	_ = service.SaveLastHealth(service.LastHealth{At: time.Now().UTC(), Status: status, Sent: err == nil})
	return err
}

func newAgentUninstallCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "uninstall",
		Short: "Stop and remove the background app",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := service.Uninstall(); err != nil {
				return exitWith(1, "Couldn't remove the background app: "+err.Error())
			}
			w := cmd.OutOrStdout()
			cfg, err := config.Load()
			if err != nil {
				fmt.Fprintln(w, "Bridget's background app is off.")
				return nil
			}
			recordAgentOff(cmd.Context(), cfg)
			fmt.Fprintf(w, "Bridget's background app is off. %s\n", fallbackLine)
			return nil
		},
	}
}

func newAgentStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show whether the background app is installed and running",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			w := cmd.OutOrStdout()
			printAgentStatus(w)
			return nil
		},
	}
}

// printAgentStatus prints installed/running and the last health report, in plain words.
func printAgentStatus(w io.Writer) {
	if ok, reason := service.Supported(); !ok {
		fmt.Fprintln(w, unsupportedLine(reason))
		return
	}
	installed, running, err := service.Status()
	switch {
	case err != nil:
		fmt.Fprintf(w, "Background app: couldn't check (%v).\n", err)
	case installed && running:
		fmt.Fprintln(w, "Background app: installed and running.")
	case installed:
		fmt.Fprintln(w, "Background app: installed, not running right now.")
	default:
		fmt.Fprintln(w, "Background app: not installed. To turn it on, run `bridget agent install`.")
	}
	h, ok := service.LoadLastHealth()
	if !ok {
		fmt.Fprintln(w, "Last report: none yet.")
		return
	}
	when := h.At.Local().Format("2006-01-02 15:04")
	if !h.Sent {
		when += ", not delivered"
	}
	fmt.Fprintf(w, "Last report (%s): %s.\n", when, service.StatusWords(h.Status))
}

// isTerminal reports whether in is an interactive terminal (tests replace it).
var isTerminal = func(in io.Reader) bool {
	f, ok := in.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
