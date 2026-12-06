package install

import (
	_ "embed"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/fsutil"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
	"github.com/aiblewmymind/bridget-cli/internal/trash"
)

//go:embed assets/SKILL.md
var skillMD string

//go:embed assets/AGENTS-block.md
var agentsBlock string

var versionRE = regexp.MustCompile(`bridget-skill-version: (\d+)`)

// SkillVersion is the embedded skill's version.
func SkillVersion() int { return skillVersion(skillMD) }

func skillVersion(s string) int {
	m := versionRE.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// SkillDirs are the skill folders for this computer (Codex only when ~/.codex exists,
// Antigravity only when ~/.gemini/config exists).
func SkillDirs() []string {
	dirs := []string{claudeSkillDir()}
	if fi, err := os.Stat(CodexDir()); err == nil && fi.IsDir() {
		dirs = append(dirs, codexSkillDir())
	}
	if HaveAntigravity() {
		dirs = append(dirs, AntigravitySkillDir())
	}
	return dirs
}

func claudeSkillDir() string { return filepath.Join(paths.Home(), ".claude", "skills", "bridget") }
func codexSkillDir() string  { return filepath.Join(CodexDir(), "skills", "bridget") }

// ownedSkillDirs is every skill folder the program may have written, present or not; unlink
// removes each that holds our versioned SKILL.md.
func ownedSkillDirs() []string {
	return []string{claudeSkillDir(), codexSkillDir(), AntigravitySkillDir()}
}

// extraSkillFolders maps the skills folders recorded by `bridget skill install --dir` to the
// bridget folder inside each.
func extraSkillFolders(extra []string) []string {
	out := make([]string, 0, len(extra))
	for _, e := range extra {
		out = append(out, filepath.Join(e, "bridget"))
	}
	return out
}

// ErrForeignSkillFolder: <dir>/bridget exists and holds something that isn't our SKILL.md, so
// it is the user's folder (or another program's) and is left untouched.
var ErrForeignSkillFolder = errors.New("that bridget folder isn't Bridget's own skill folder")

// ours reports whether b is our skill file: named bridget and carrying our version marker.
func ours(b []byte) bool {
	return strings.Contains(string(b), "name: bridget") && skillVersion(string(b)) > 0
}

// osMetadata is what an OS file browser drops into any folder it shows; it isn't the user's.
func osMetadata(name string) bool { return name == ".DS_Store" }

// SkillInto writes <dir>/bridget/SKILL.md (the skills folder of any AI that reads skills).
// An existing <dir>/bridget is written only when it holds nothing but our own SKILL.md, so a
// user's folder named bridget (in any letter case, on a case-insensitive disk) is never
// written into, and unlink never has a reason to touch it.
func SkillInto(dir string) error {
	folder := filepath.Join(dir, "bridget")
	if fi, err := os.Lstat(folder); err == nil {
		if !fi.IsDir() {
			return ErrForeignSkillFolder
		}
		entries, err := os.ReadDir(folder)
		if err != nil {
			return err
		}
		for _, e := range entries {
			switch {
			case osMetadata(e.Name()):
			case e.Name() == "SKILL.md" && e.Type().IsRegular():
				b, err := os.ReadFile(filepath.Join(folder, e.Name()))
				if err != nil || !ours(b) {
					return ErrForeignSkillFolder
				}
			default:
				return ErrForeignSkillFolder
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return fsutil.WriteAtomic(filepath.Join(folder, "SKILL.md"), []byte(skillMD), 0o644)
}

// AntigravitySkill writes the Antigravity skill where it is absent or an older copy of ours;
// a foreign SKILL.md there is left alone. Used once, for users who had Antigravity before
// this program installed its skill (see the antigravity_skill_offered config flag).
func AntigravitySkill() error {
	p := filepath.Join(AntigravitySkillDir(), "SKILL.md")
	b, err := os.ReadFile(p)
	if err == nil && (!ours(b) || skillVersion(string(b)) >= SkillVersion()) {
		return nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return fsutil.WriteAtomic(p, []byte(skillMD), 0o644)
}

// Skill writes SKILL.md where absent or older than the embedded version.
func Skill() error {
	var errs []error
	for _, d := range SkillDirs() {
		p := filepath.Join(d, "SKILL.md")
		if b, err := os.ReadFile(p); err == nil && skillVersion(string(b)) >= SkillVersion() {
			continue
		}
		if err := fsutil.WriteAtomic(p, []byte(skillMD), 0o644); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Refresh brings an installed skill and AGENTS.md block up to this program's version. It runs
// on every sync because `bridget update` runs in the old program, which only knows its own
// copies. It never recreates a skill folder or a block the user removed.
func Refresh(folder, folderID string, extra []string) error {
	var errs []error
	for _, d := range append(SkillDirs(), extraSkillFolders(extra)...) {
		p := filepath.Join(d, "SKILL.md")
		b, err := os.ReadFile(p)
		if err != nil || !strings.Contains(string(b), "name: bridget") || skillVersion(string(b)) >= SkillVersion() {
			continue
		}
		if err := fsutil.WriteAtomic(p, []byte(skillMD), 0o644); err != nil {
			errs = append(errs, err)
		}
	}
	if folder != "" {
		b, err := os.ReadFile(filepath.Join(folder, "AGENTS.md"))
		if err == nil && strings.Contains(string(b), "<!-- bridget:start") && !strings.Contains(string(b), agentsStart) {
			if err := AgentsBlock(folder, folderID); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// RemoveSkills deletes our SKILL.md from each skill folder (only when it is our versioned
// file), then the folder itself only if that left it empty. It never removes a folder's other
// contents: a folder can turn out to be the user's (a same-named folder on a case-insensitive
// disk, or files the user added next to ours).
func RemoveSkills(extra []string) error {
	var errs []error
	for _, d := range append(ownedSkillDirs(), extraSkillFolders(extra)...) {
		p := filepath.Join(d, "SKILL.md")
		if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil || !ours(b) {
			continue
		}
		if err := os.Remove(p); err != nil {
			errs = append(errs, err)
			continue
		}
		_ = os.Remove(d) // fails, harmlessly, when the folder still holds anything else
	}
	return errors.Join(errs...)
}

const (
	agentsStart = "<!-- bridget:start v5 -->"
	agentsEnd   = "<!-- bridget:end -->"
)

// AgentsBlock inserts or replaces our block in <folder>/AGENTS.md, never touching text outside
// the markers. An existing AGENTS.md is copied to the folder's trash first.
func AgentsBlock(folder, folderID string) error {
	p := filepath.Join(folder, "AGENTS.md")
	b, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	block := agentsStart + "\n" + strings.TrimRight(agentsBlock, "\n") + "\n" + agentsEnd
	s := string(b)
	var next string
	if i := strings.Index(s, "<!-- bridget:start"); i >= 0 {
		j := strings.Index(s[i:], agentsEnd)
		if j < 0 {
			return errors.New("AGENTS.md has a Bridget start marker without an end marker; left untouched")
		}
		next = s[:i] + block + s[i+j+len(agentsEnd):]
	} else if s == "" {
		next = block + "\n"
	} else {
		sep := "\n"
		if !strings.HasSuffix(s, "\n") {
			sep = "\n\n"
		} else if !strings.HasSuffix(s, "\n\n") {
			sep = "\n"
		}
		next = s + sep + block + "\n"
	}
	if next == s {
		return nil
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(p); err == nil {
		mode = fi.Mode().Perm()
		if _, err := trash.Open(folderID, time.Now()).Keep(folder, "AGENTS.md"); err != nil {
			return err
		}
	}
	return fsutil.WriteAtomic(p, []byte(next), mode)
}
