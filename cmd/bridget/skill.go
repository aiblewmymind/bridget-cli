package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aiblewmymind/bridget-cli/internal/canon"
	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/install"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
	"github.com/spf13/cobra"
)

func newSkillCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "skill", Short: "Install Bridget's skill for a folder AI"}
	var dir string
	installCmd := &cobra.Command{
		Use:   "install",
		Short: "Put Bridget's skill in the skills folder of any AI that reads skills",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runSkillInstall(cmd, dir)
		},
	}
	installCmd.Flags().StringVar(&dir, "dir", "", "the folder that holds skill folders (Bridget's goes in <dir>/bridget)")
	_ = installCmd.MarkFlagRequired("dir")
	cmd.AddCommand(installCmd)
	return cmd
}

func runSkillInstall(cmd *cobra.Command, dir string) error {
	cfg, err := config.Load()
	if errors.Is(err, config.ErrNotLinked) {
		fmt.Fprintln(cmd.OutOrStdout(), "Bridget isn't set up on this computer.")
		return exitWith(8, "")
	}
	if err != nil {
		return err
	}
	// Canonicalize the target (a literal ~, relative paths, symlinks, letter case). A folder
	// that doesn't exist yet is resolved through its nearest existing parent.
	target, err := canonAllowMissing(expandTilde(dir))
	if err != nil {
		return exitWith(2, "Bridget can't use that folder: "+dir+" isn't a folder it can write to.\n")
	}
	if fi, err := os.Stat(target); err == nil && !fi.IsDir() {
		return exitWith(2, "Bridget can't use that folder: "+dir+" is a file, not a folder.\n")
	}
	linked, err := canon.Path(cfg.Folder)
	if err != nil {
		return exitWith(2, "Bridget can't find your shared folder, so it can't check where to put the skill. Run `bridget status` to see what's wrong.\n")
	}
	// The skill lands in <dir>/bridget. Canonicalize that folder too: on a case-insensitive
	// disk <dir>/bridget can be the linked folder spelled <dir>/Bridget, and canon gives it its
	// on-disk spelling. It must not be inside the linked folder (the skill would sync into the
	// notebook), and the linked folder must not be inside it (unlink would remove a folder
	// that holds the user's notebook).
	written, err := canonAllowMissing(filepath.Join(target, "bridget"))
	if err != nil {
		return exitWith(2, "Bridget can't use that folder: "+dir+" isn't a folder it can write to.\n")
	}
	if inside(linked, target) || inside(linked, written) {
		return exitWith(2, "That folder is inside your shared folder, so Bridget's own skill would sync into your notebook as if it were yours. Pick the AI's own skills folder instead.\n")
	}
	if inside(written, linked) {
		return exitWith(2, "Bridget's skill would go in "+written+", which holds your shared folder. Pick the AI's own skills folder instead.\n")
	}
	if err := install.SkillInto(target); err != nil {
		if errors.Is(err, install.ErrForeignSkillFolder) {
			return exitWith(2, written+" already exists and isn't Bridget's, so Bridget left it alone. Pick the AI's own skills folder, or move that folder first.\n")
		}
		return err
	}
	if !slices.Contains(cfg.ExtraSkillDirs, target) {
		cfg.ExtraSkillDirs = append(cfg.ExtraSkillDirs, target)
		if err := config.Save(cfg); err != nil {
			return err
		}
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Bridget's skill is installed in %s.\n", filepath.Join(target, "bridget"))
	return nil
}

// expandTilde expands a leading ~ or ~/ (an AI that quotes the path passes it literally).
func expandTilde(p string) string {
	if p == "~" {
		return paths.Home()
	}
	if strings.HasPrefix(p, "~/") || (filepath.Separator == '\\' && strings.HasPrefix(p, `~\`)) {
		return filepath.Join(paths.Home(), p[2:])
	}
	return p
}

// inside reports whether p is root or below it.
func inside(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !hasDotDotPrefix(rel))
}

func hasDotDotPrefix(rel string) bool {
	return len(rel) >= 3 && rel[:2] == ".." && os.IsPathSeparator(rel[2])
}

// canonAllowMissing canonicalizes p, resolving the deepest existing ancestor and appending
// the missing remainder.
func canonAllowMissing(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	rest := ""
	cur := abs
	for {
		if _, err := os.Lstat(cur); err == nil {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
	c, err := canon.Path(cur)
	if err != nil {
		return "", err
	}
	return filepath.Join(c, rest), nil
}
