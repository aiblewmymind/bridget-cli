package scan

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-git/go-git/v5/plumbing/format/gitignore"
)

// ignores is the walk's ignore rules: the .gitignore files met on the way down plus the
// server's excludes. Run and Stats share it, so the background app's change check skips
// exactly what a pass skips.
type ignores struct {
	patterns []gitignore.Pattern
	m        gitignore.Matcher
	server   gitignore.Matcher
}

func newIgnores(root string, serverExcludes []string) *ignores {
	ig := &ignores{}
	if len(serverExcludes) > 0 {
		var sp []gitignore.Pattern
		for _, l := range serverExcludes {
			sp = append(sp, gitignore.ParsePattern(l, nil))
		}
		ig.server = gitignore.NewMatcher(sp)
	}
	ig.readDir(root, nil)
	return ig
}

// readDir adds absDir's .gitignore (domain: its slash path parts under the root).
func (ig *ignores) readDir(absDir string, domain []string) {
	b, err := os.ReadFile(filepath.Join(absDir, ".gitignore"))
	if err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimRight(line, "\r")
			if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
				continue
			}
			ig.patterns = append(ig.patterns, gitignore.ParsePattern(line, domain))
		}
	}
	ig.m = gitignore.NewMatcher(ig.patterns)
}

func (ig *ignores) match(parts []string, isDir bool) bool {
	return ig.m.Match(parts, isDir) || (ig.server != nil && ig.server.Match(parts, isDir))
}

// isProjectDir: a folder holding .git is a code project; the walk doesn't descend into it.
func isProjectDir(abs string) bool {
	_, err := os.Lstat(filepath.Join(abs, ".git"))
	return err == nil
}

// Stat is a file's size and modification time, as lstat reports them.
type Stat struct {
	Size    int64
	MtimeNs int64
}

// Stats walks root with the same ignore rules as Run (always-excluded names, .gitignore,
// the server's excludes, code projects, our own temp files and the folder id file) and
// returns each remaining file's size and mtime, keyed by its NFC slash path. It never opens
// a file, so it never hashes and never downloads a cloud placeholder. Unreadable subfolders
// are left out; an unreadable root is an error.
func Stats(ctx context.Context, root string, serverExcludes []string) (map[string]Stat, error) {
	ig := newIgnores(root, serverExcludes)
	out := map[string]Stat{}
	err := filepath.WalkDir(root, func(abs string, d fs.DirEntry, werr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if werr != nil {
			if abs == root {
				return werr
			}
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if abs == root {
			return nil
		}
		relOS, _ := filepath.Rel(root, abs)
		rel := NFC(relOS)
		parts := strings.Split(rel, "/")
		name := d.Name()
		if d.IsDir() {
			if alwaysExcludedDir(name) || ig.match(parts, true) || isProjectDir(abs) {
				return filepath.SkipDir
			}
			ig.readDir(abs, parts)
			return nil
		}
		if rel == FolderIDFile || IsTempName(name) || alwaysExcludedFile(rel, name) || ig.match(parts, false) {
			return nil
		}
		fi, err := os.Lstat(abs)
		if err != nil {
			return nil
		}
		out[rel] = Stat{Size: fi.Size(), MtimeNs: fi.ModTime().UnixNano()}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
