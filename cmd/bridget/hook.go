package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/canon"
	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/creds"
	"github.com/aiblewmymind/bridget-cli/internal/install"
	"github.com/aiblewmymind/bridget-cli/internal/scan"
	bsync "github.com/aiblewmymind/bridget-cli/internal/sync"
	"github.com/aiblewmymind/bridget-cli/internal/trash"
	"github.com/spf13/cobra"
)

// hookOutputMax keeps hook stdout under Claude Code's 10,000-character inline limit.
const hookOutputMax = 9500

// hookDeadline and briefTimeout bound the hook (timeout 20 s in the hook entry, C11).
var (
	hookDeadline = 8 * time.Second
	briefTimeout = 3 * time.Second
)

func newHookCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "hook", Short: "Session-start hooks (run by Claude Code, Codex and Antigravity)", Hidden: true}
	for sub, label := range map[string]string{"claude-session-start": "Claude Code", "codex-session-start": "Codex"} {
		label := label
		cmd.AddCommand(&cobra.Command{
			Use:  sub,
			Args: cobra.NoArgs,
			RunE: func(c *cobra.Command, _ []string) error {
				runHook(c.Context(), c.InOrStdin(), c.OutOrStdout(), label, false)
				return nil // always exit 0: a hook must never break a session
			},
		})
	}
	// Generic hook for any folder AI: `hook session-start --as "<AI name>"` (plain text, like
	// Claude's) and `hook command --as "<AI name>"`, which prints the line to put in that AI's
	// hook settings.
	var asSession, asCommand string
	sessionCmd := &cobra.Command{
		Use:  "session-start",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			label := strings.TrimSpace(asSession)
			if label == "" {
				label = "AI" // `--as ""`: the same default as no flag
			}
			runHook(c.Context(), c.InOrStdin(), c.OutOrStdout(), label, true)
			return nil // always exit 0
		},
	}
	sessionCmd.Flags().StringVar(&asSession, "as", "AI", "the AI's name, shown as the author of its changes")
	commandCmd := &cobra.Command{
		Use:  "command",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			_, line, err := install.CommandAs("session-start", runtime.GOOS, asCommand)
			if err != nil {
				return err
			}
			fmt.Fprintln(c.OutOrStdout(), line)
			return nil
		},
	}
	commandCmd.Flags().StringVar(&asCommand, "as", "AI", "the AI's name")
	cmd.AddCommand(sessionCmd, commandCmd)
	cmd.AddCommand(&cobra.Command{
		Use:  "antigravity-session-start",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			var buf bytes.Buffer
			runHook(c.Context(), c.InOrStdin(), &buf, "Antigravity", true)
			fmt.Fprintln(c.OutOrStdout(), antigravityOutput(buf.String()))
			return nil // always exit 0
		},
	})
	return cmd
}

// antigravityOutput wraps the hook's context in Antigravity's SessionStart JSON (its stdout
// must be JSON; plain text isn't taken as context). No context: an empty object.
func antigravityOutput(text string) string {
	if text == "" {
		return "{}"
	}
	type sm struct {
		SystemMessage string `json:"systemMessage"`
	}
	type step struct {
		SystemMessage sm `json:"systemMessage"`
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(struct {
		InjectSteps []step `json:"injectSteps"`
	}{[]step{{sm{text}}}})
	return strings.TrimRight(b.String(), "\n")
}

type hookInput struct {
	Cwd    string `json:"cwd"`
	Source string `json:"source"`
}

// findLinked walks up from cwd to the filesystem root looking for the linked folder: a
// directory holding .amplifiers-folder-id whose canonical path and id match config.json.
// Nothing but stat runs until an id file is found; a foreign id doesn't stop the walk.
func findLinked(cwd string) (config.Config, string, bool) {
	if cwd == "" {
		return config.Config{}, "", false
	}
	dir := filepath.Clean(cwd)
	var cfg *config.Config
	for {
		if _, err := os.Stat(filepath.Join(dir, scan.FolderIDFile)); err == nil {
			if cfg == nil {
				c, err := config.Load()
				if err != nil {
					return config.Config{}, "", false
				}
				cfg = &c
			}
			if cd, err := canon.Path(dir); err == nil && canon.Same(cd, cfg.Folder) {
				if id, err := os.ReadFile(filepath.Join(dir, scan.FolderIDFile)); err == nil && strings.TrimSpace(string(id)) == cfg.FolderID {
					return *cfg, cd, true
				}
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return config.Config{}, "", false
		}
		dir = parent
	}
}

// focusFor is the folder the brief focuses on: the session's folder relative to the root, or,
// inside a code project, the nearest folder above the project (C25).
func focusFor(root, cwd string) string {
	cc, err := canon.Path(cwd)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(root, cc)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return ""
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	focus := parts
	for i := range parts {
		dir := filepath.Join(append([]string{root}, parts[:i+1]...)...)
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			focus = parts[:i] // the first project on the way down: focus above it
			break
		}
	}
	return strings.Join(focus, "/")
}

// runHook syncs and prints the session-start context for the linked folder holding the
// session's folder (stdin's cwd). cwdFallback uses the process's working folder when stdin
// has no cwd (hosts that don't send one); Claude Code and Codex always send it, so for them a
// missing cwd stays a silent no-op.
func runHook(ctx context.Context, stdin io.Reader, w io.Writer, label string, cwdFallback bool) {
	var in hookInput
	b, _ := io.ReadAll(io.LimitReader(stdin, 1<<20))
	_ = json.Unmarshal(b, &in)
	if in.Cwd == "" && cwdFallback {
		in.Cwd, _ = os.Getwd()
	}
	cfg, root, ok := findLinked(in.Cwd)
	if !ok {
		return // outside any linked folder: no output, no network
	}
	tok, err := creds.Load(cfg.ContextHost)
	if err != nil {
		fmt.Fprintln(w, "This computer is signed out of your shared context. Run Bridget setup again.")
		return
	}
	cfg = refreshInstalls(cfg, root) // best effort, before the pass so the new block syncs
	c := api.New(cfg.Server, tok, label, nil)
	sctx, cancel := context.WithTimeout(ctx, hookDeadline+2*time.Second)
	rep, perr := bsync.Pass(sctx, bsync.Options{Config: cfg, Label: label, Client: c, Deadline: time.Now().Add(hookDeadline), LockWait: 2 * time.Second, UpdateCheck: updateCheckFor(cfg)})
	cancel()
	code := bsync.ExitCode(rep, perr)
	status := hookStatus(rep, perr, code)
	if in.Source == "resume" || in.Source == "fork" {
		if status != "" {
			fmt.Fprintln(w, status)
		}
		return
	}
	bctx, bcancel := context.WithTimeout(ctx, briefTimeout)
	brief, berr := c.Brief(bctx, "", focusFor(root, in.Cwd))
	bcancel()
	if berr != nil && rep.Unavailable {
		return // offline: print nothing, never block the session
	}
	var out strings.Builder
	out.WriteString(status + "\n")
	if rep.UpdateAvailable != "" {
		out.WriteString(updateLine(rep.UpdateAvailable) + "\n")
	}
	if sz, err := trash.Size(cfg.FolderID); err == nil && sz > trash.WarnBytes {
		out.WriteString(bsync.TrashWarning(sz) + "\n")
	}
	if berr == nil && brief != "" {
		out.WriteString(sessionLines(cfg) + "\n" + brief + "\n")
	}
	fmt.Fprint(w, truncateLines(out.String(), hookOutputMax))
}

// contextLine tells the AI the brief below is its Bridget context, so the start line in its
// global instructions (call my_context first) has nothing left to do in this folder.
const contextLine = "Your Bridget context for this session is below: the same text Bridget's `my_context` gives. " +
	"It replaces the `my_context` call your instructions ask for at the start, so don't make that call. " +
	"The shared files are in this folder: read them directly, using the map to find what you need, " +
	"and use Bridget's search only for what isn't here."

// agentSyncLine tells the AI the background app keeps the folder current, so it doesn't sync
// before reading; one sync after a change still shares it at once instead of within a minute.
const agentSyncLine = "The background app on this computer keeps this folder in sync within about a minute, " +
	"so read files without running `bridget sync` first. " +
	"After you change files, run `bridget sync` once so the user's other AIs see the change right away."

// sessionLines is what the hook and `bridget brief` print before the brief.
func sessionLines(cfg config.Config) string {
	s := contextLine + "\n"
	if cfg.Agent == config.AgentOn {
		s += agentSyncLine + "\n"
	}
	return s
}

// updateLine tells the AI about a newer Bridget; installing stays the user's call.
func updateLine(v string) string {
	return "Bridget " + v + " is available. Offer the user, once, to run `bridget update`."
}

// hookStatus is the one status line printed before the brief.
func hookStatus(rep bsync.Report, err error, code int) string {
	switch {
	case rep.LockBusy:
		return "Another sync is running; files may change shortly."
	case code == 0:
		if rep.Exec.Partial {
			return "Your shared context folder is mostly up to date; the rest syncs next time."
		}
		return "Your shared context folder is up to date."
	case code == 5:
		if rep.Exec.Partial && !rep.Unavailable {
			return "Your shared context folder is mostly up to date; the rest syncs next time."
		}
		return "The folder couldn't sync just now; files may be out of date."
	}
	return bsync.Message(rep, err)
}

// truncateLines cuts s to at most max characters at a line boundary.
func truncateLines(s string, max int) string {
	if len([]rune(s)) <= max {
		return s
	}
	r := []rune(s)[:max]
	cut := string(r)
	if i := strings.LastIndex(cut, "\n"); i > 0 {
		cut = cut[:i+1]
	}
	return cut
}
