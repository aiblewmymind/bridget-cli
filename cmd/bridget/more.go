package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/creds"
	"github.com/aiblewmymind/bridget-cli/internal/exec"
	"github.com/aiblewmymind/bridget-cli/internal/hash"
	"github.com/aiblewmymind/bridget-cli/internal/install"
	"github.com/aiblewmymind/bridget-cli/internal/lock"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
	"github.com/aiblewmymind/bridget-cli/internal/scan"
	"github.com/aiblewmymind/bridget-cli/internal/service"
	"github.com/aiblewmymind/bridget-cli/internal/state"
	bsync "github.com/aiblewmymind/bridget-cli/internal/sync"
	"github.com/aiblewmymind/bridget-cli/internal/trash"
	"github.com/spf13/cobra"
)

func newUnlinkCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "unlink",
		Short: "Stop sharing this computer's folder (its files are untouched)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if errors.Is(err, config.ErrNotLinked) {
				fmt.Fprintln(cmd.OutOrStdout(), "Bridget isn't set up on this computer.")
				return exitWith(8, "")
			}
			if err != nil {
				return err
			}
			// Order matters: stop the background app first, so a pass it has in flight can't
			// post after the release and undo it; then tell the server (it needs
			// the credential, still in place); then remove what link added. Both best effort.
			if err := service.Uninstall(); err != nil {
				fmt.Fprintf(cmd.OutOrStdout(), "Couldn't remove the background app: %v\n", err)
			}
			_ = postHealth(cmd.Context(), cfg, api.HealthBody{Unlinked: true}, "unlinked")
			// Nothing inside the linked folder is touched.
			_ = os.Remove(paths.FolderState(cfg.FolderID))
			_ = creds.Remove(cfg.ContextHost)
			_ = install.RemoveHooks()
			_ = install.RemoveSkills(cfg.ExtraSkillDirs)
			if err := config.Remove(); err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			fmt.Fprintln(w, "This folder is no longer shared. Its files are untouched, and AI sessions no longer sync it at start-up.")
			fmt.Fprintf(w, "Safety copies of files Bridget replaced stay in %s for 30 days.\n", paths.Trash(cfg.FolderID))
			fmt.Fprintln(w, "To free the folder for another computer, use Bridget's `connect_computer` revoke for this computer.")
			return nil
		},
	}
}

func newBriefCmd() *cobra.Command {
	var about, focus string
	cmd := &cobra.Command{
		Use:   "brief",
		Short: "Print the brief your AIs start with",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, c, err := clientFor("")
			if errors.Is(err, config.ErrNotLinked) {
				return exitWith(8, "")
			}
			if errors.Is(err, errSignedOut) {
				return exitWith(4, "")
			}
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			if sz, err := trash.Size(cfg.FolderID); err == nil && sz > trash.WarnBytes {
				fmt.Fprintln(w, bsync.TrashWarning(sz))
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
			defer cancel()
			text, err := c.Brief(ctx, about, focus)
			if err != nil {
				if api.IsSignedOut(err) {
					return exitWith(4, "")
				}
				return exitWith(5, "")
			}
			fmt.Fprint(w, sessionLines(cfg))
			fmt.Fprintln(w, text)
			return nil
		},
	}
	cmd.Flags().StringVar(&about, "about", "", "what the user is asking about")
	cmd.Flags().StringVar(&focus, "focus", "", "a folder to focus on, e.g. clients/acme")
	return cmd
}

func newClaimCmd() *cobra.Command {
	var as string
	cmd := &cobra.Command{
		Use:   "claim <task path>",
		Short: "Start a task so no other AI starts it too",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p := scan.NFC(args[0])
			rep, err := runSync(cmd.Context(), as, false, false, time.Time{}, 30*time.Second)
			if code := bsync.ExitCode(rep, err); code != 0 && code != 2 {
				fmt.Fprintln(cmd.OutOrStdout(), bsync.Message(rep, err))
				return exitWith(code, "")
			}
			cfg, c, err := clientFor(as)
			if err != nil {
				return err
			}
			st, _ := state.Load(paths.FolderState(cfg.FolderID))
			e, ok := st.Files[p]
			if !ok {
				return exitWith(1, fmt.Sprintf("%s isn't in your shared context.", p))
			}
			r, err := c.ClaimTask(cmd.Context(), p, e.BaseCommit)
			if err != nil {
				return exitWith(5, "Bridget couldn't reach your shared context just now.")
			}
			w := cmd.OutOrStdout()
			switch r.Outcome {
			case "claimed":
				_, _ = runSync(cmd.Context(), as, false, false, time.Time{}, 30*time.Second)
				fmt.Fprintf(w, "You've claimed %s.\n", p)
				return nil
			case "taken":
				by := r.By
				if by == "" {
					by = "Someone else"
				}
				fmt.Fprintf(w, "%s is already doing this task.\n", by)
				return exitWith(2, "")
			case "not_a_task":
				return exitWith(1, fmt.Sprintf("%s isn't a task.", p))
			default:
				return exitWith(1, fmt.Sprintf("%s isn't in your shared context.", p))
			}
		},
	}
	cmd.Flags().StringVar(&as, "as", "", "your AI's name")
	return cmd
}

func newRestoreCmd() *cobra.Command {
	var ver, as string
	var list, local, noSync bool
	var pick int
	cmd := &cobra.Command{
		Use:   "restore [<path>]",
		Short: "List or bring back an earlier version of a file",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			w := cmd.OutOrStdout()
			rel := ""
			if len(args) == 1 {
				rel = scan.NFC(args[0])
			}
			cfg, c, err := clientFor(as)
			if errors.Is(err, config.ErrNotLinked) {
				return exitWith(8, "")
			}
			// Restores take the sync lock and never write inside a code project (review M10).
			if rel != "" && inProject(cfg, rel) {
				return exitWith(1, fmt.Sprintf("%s is inside a code project; Bridget doesn't change files there.", rel))
			}
			if local {
				items, err := trash.List(cfg.FolderID, rel)
				if err != nil {
					return err
				}
				if pick == 0 {
					if len(items) == 0 {
						fmt.Fprintln(w, "No safety copies kept.")
					}
					for i, it := range items {
						fmt.Fprintf(w, "%d  %s  %s  %s  (replaced by a sync)\n", i+1, it.At.Local().Format("2006-01-02 15:04"), it.Path, humanBytes(it.Size))
					}
					return nil
				}
				if pick < 1 || pick > len(items) {
					return exitWith(1, "No safety copy with that number; run `bridget restore --local` to list them.")
				}
				it := items[pick-1]
				if inProject(cfg, it.Path) {
					return exitWith(1, fmt.Sprintf("%s is inside a code project; Bridget doesn't change files there.", it.Path))
				}
				release, lerr := lock.Acquire(cmd.Context(), 30*time.Second)
				if lerr != nil {
					return exitWith(5, "Another sync is running; try again in a moment.")
				}
				b, err := os.ReadFile(it.TrashPath)
				if err != nil {
					return err
				}
				err = exec.SafeReplace(cfg.Folder, trash.Open(cfg.FolderID, time.Now()), it.Path, b, "")
				release()
				if err != nil {
					return exitWith(1, "Couldn't put it back: "+err.Error())
				}
				fmt.Fprintf(w, "Put back %s from %s.\n", it.Path, it.At.Local().Format("2006-01-02 15:04"))
				if !noSync {
					rep, err := runSync(cmd.Context(), as, false, false, time.Time{}, 30*time.Second)
					fmt.Fprintln(w, bsync.Message(rep, err))
				}
				return nil
			}
			if rel == "" {
				return exitWith(1, "Name a file: `bridget restore <path>`, or `bridget restore --local` for safety copies.")
			}
			if errors.Is(err, errSignedOut) {
				return exitWith(4, "")
			}
			if err != nil {
				return err
			}
			if lf, ok := scanOne(cfg, rel); ok && lf.Kind == scan.KindDoc {
				fmt.Fprintln(w, "Earlier versions of documents aren't kept yet. `bridget restore --local` lists safety copies on this computer.")
				return nil
			}
			if ver == "" || list {
				h, err := c.History(cmd.Context(), rel, 20)
				if err != nil {
					return exitWith(5, "Bridget couldn't reach your shared context just now.")
				}
				if len(h.Entries) == 0 {
					fmt.Fprintln(w, "No earlier versions found.")
				}
				for _, e := range h.Entries {
					fmt.Fprintf(w, "%s · %s · %s · version %s\n", time.Unix(e.At, 0).Local().Format("2006-01-02 15:04"), e.Author, changeWord(e.Change), shortV(e.Version))
				}
				return nil
			}
			// Sync first; refuse if the file has edits that aren't shared yet.
			rep, err := runSync(cmd.Context(), as, false, false, time.Time{}, 30*time.Second)
			if code := bsync.ExitCode(rep, err); code != 0 {
				fmt.Fprintln(w, bsync.Message(rep, err))
				return exitWith(code, "")
			}
			st, _ := state.Load(paths.FolderState(cfg.FolderID))
			e := st.Files[rel]
			cur, rerr := os.ReadFile(cfg.Folder + string(os.PathSeparator) + rel)
			if rerr == nil && e.LocalHash != "" && hash.BlobOID(cur) != e.LocalHash && hash.NormText(cur) != e.NormHash {
				return exitWith(1, fmt.Sprintf("Sync or undo your edits to %s first.", rel))
			}
			full := resolveVersion(cmd.Context(), c, rel, ver)
			ra, err := c.ReadAt(cmd.Context(), rel, full)
			if err != nil || ra.Kind != "file" || ra.Text == nil {
				return exitWith(1, "That version can't be read.")
			}
			expect := ""
			if rerr == nil {
				expect = hash.BlobOID(cur)
			}
			release, lerr := lock.Acquire(cmd.Context(), 30*time.Second)
			if lerr != nil {
				return exitWith(5, "Another sync is running; try again in a moment.")
			}
			err = exec.SafeReplace(cfg.Folder, trash.Open(cfg.FolderID, time.Now()), rel, []byte(*ra.Text), expect)
			release()
			if err != nil {
				return exitWith(1, "Couldn't restore it: "+err.Error())
			}
			rep, err = runSync(cmd.Context(), as, false, false, time.Time{}, 30*time.Second)
			fmt.Fprintf(w, "Restored %s to the version from %s.\n", rel, shortV(full))
			fmt.Fprintln(w, bsync.Message(rep, err))
			return nil
		},
	}
	cmd.Flags().StringVar(&ver, "version", "", "the version to bring back (from the list)")
	cmd.Flags().BoolVar(&list, "list", false, "list versions")
	cmd.Flags().BoolVar(&local, "local", false, "safety copies on this computer")
	cmd.Flags().IntVar(&pick, "pick", 0, "the safety copy to put back (number from the list)")
	cmd.Flags().BoolVar(&noSync, "no-sync", false, "don't sync after putting a copy back")
	cmd.Flags().StringVar(&as, "as", "", "your AI's name")
	return cmd
}

func changeWord(c string) string {
	switch c {
	case "added":
		return "added"
	case "deleted":
		return "deleted"
	}
	return "changed"
}

func shortV(v string) string {
	if len(v) > 8 {
		return v[:8]
	}
	return v
}

// resolveVersion expands a short version (as listed) to the full one from history.
func resolveVersion(ctx context.Context, c *api.Client, rel, v string) string {
	if len(v) >= 40 {
		return v
	}
	h, err := c.History(ctx, rel, 50)
	if err != nil {
		return v
	}
	for _, e := range h.Entries {
		if len(e.Version) >= len(v) && e.Version[:len(v)] == v {
			return e.Version
		}
	}
	return v
}

// inProject reports a path inside a code project of the linked folder.
func inProject(cfg config.Config, rel string) bool {
	sc, err := scan.Run(context.Background(), scan.Options{Root: cfg.Folder})
	return err == nil && sc.InSkipSet(rel)
}

func scanOne(cfg config.Config, rel string) (scan.LocalFile, bool) {
	sc, err := scan.Run(context.Background(), scan.Options{Root: cfg.Folder})
	if err != nil {
		return scan.LocalFile{}, false
	}
	lf, ok := sc.Files[rel]
	return lf, ok
}

var _ = strconv.Itoa
