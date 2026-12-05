// Package projects reads a code project's metadata (online address, last change) without
// running git: plain, capped, read-only reads of its .git files.
package projects

import (
	"bufio"
	"bytes"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aiblewmymind/bridget-cli/internal/api"
)

// AttrReader is satisfied by scan.AttrReader (declared here to avoid an import cycle).
type AttrReader interface {
	IsPlaceholder(path string, fi fs.FileInfo) bool
}

const (
	maxConfig  = 64 << 10
	maxLogTail = 4 << 10
	maxGitFile = 4 << 10
)

// readCapped reads at most max bytes of a file, refusing placeholders (never opened).
func readCapped(p string, max int64, attr AttrReader) ([]byte, bool) {
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, false
	}
	if attr != nil && attr.IsPlaceholder(p, fi) {
		return nil, false
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max))
	return b, err == nil
}

// readTail reads the last max bytes of a file, refusing placeholders.
func readTail(p string, max int64, attr AttrReader) ([]byte, bool) {
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, false
	}
	if attr != nil && attr.IsPlaceholder(p, fi) {
		return nil, false
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	if fi.Size() > max {
		if _, err := f.Seek(fi.Size()-max, io.SeekStart); err != nil {
			return nil, false
		}
	}
	b, err := io.ReadAll(io.LimitReader(f, max))
	return b, err == nil
}

// Read describes the project in dir (rel is its path inside the linked folder). Any error
// leaves a field null; it never fails and never writes.
func Read(dir, rel string, attr AttrReader) api.Project {
	p := api.Project{Path: rel}
	gitDir := filepath.Join(dir, ".git")
	fi, err := os.Lstat(gitDir)
	if err != nil {
		return p
	}
	if fi.Mode().IsRegular() {
		b, ok := readCapped(gitDir, maxGitFile, attr)
		if !ok {
			return p
		}
		line := strings.TrimSpace(string(b))
		if !strings.HasPrefix(line, "gitdir:") {
			return p
		}
		gd := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
		if !filepath.IsAbs(gd) {
			gd = filepath.Join(dir, gd)
		}
		gitDir = gd
	} else if !fi.IsDir() {
		return p
	}
	commonDir := gitDir
	if b, ok := readCapped(filepath.Join(gitDir, "commondir"), maxGitFile, attr); ok {
		cd := strings.TrimSpace(string(b))
		if cd != "" {
			if !filepath.IsAbs(cd) {
				cd = filepath.Join(gitDir, cd)
			}
			commonDir = cd
		}
	}
	if b, ok := readCapped(filepath.Join(commonDir, "config"), maxConfig, attr); ok {
		if u := originURL(b); u != "" {
			p.Address = DisplayAddress(u)
		}
	}
	if b, ok := readTail(filepath.Join(gitDir, "logs", "HEAD"), maxLogTail, attr); ok && len(bytes.TrimSpace(b)) > 0 {
		at, msg := parseReflogTail(b)
		p.LastChangeAt, p.LastChange = at, msg
		return p
	}
	if hfi, err := os.Lstat(filepath.Join(gitDir, "HEAD")); err == nil && !(attr != nil && attr.IsPlaceholder(filepath.Join(gitDir, "HEAD"), hfi)) {
		t := hfi.ModTime().UTC()
		p.LastChangeAt = &t
	}
	return p
}

// originURL extracts [remote "origin"] url from a git config.
func originURL(cfg []byte) string {
	sc := bufio.NewScanner(bytes.NewReader(cfg))
	in := false
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(l, "[") {
			n := strings.ToLower(strings.Join(strings.Fields(strings.Trim(l, "[]")), " "))
			in = n == `remote "origin"`
			continue
		}
		if in {
			k, v, ok := strings.Cut(l, "=")
			if ok && strings.TrimSpace(strings.ToLower(k)) == "url" {
				return strings.Trim(strings.TrimSpace(v), `"`)
			}
		}
	}
	return ""
}

var reflogLine = regexp.MustCompile(`^[0-9a-f]+ [0-9a-f]+ .*> (\d+) [+-]\d{4}\t?(.*)$`)

// parseReflogTail parses the last line of logs/HEAD:
// "<old> <new> <name> <email> <unix> <tz>\t<message>".
func parseReflogTail(b []byte) (*time.Time, *string) {
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	last := lines[len(lines)-1]
	m := reflogLine.FindStringSubmatch(last)
	if m == nil {
		return nil, nil
	}
	sec, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return nil, nil
	}
	t := time.Unix(sec, 0).UTC()
	msg := m[2]
	var out *string
	for _, pre := range []string{"commit (initial): ", "commit (amend): ", "commit: ", "pull", "merge "} {
		if strings.HasPrefix(msg, pre) {
			s := msg
			if i := strings.Index(msg, ": "); i >= 0 {
				s = msg[i+2:]
			}
			s = strings.Join(strings.Fields(s), " ")
			if utf8.RuneCountInString(s) > api.MaxProjectLastChange {
				s = string([]rune(s)[:api.MaxProjectLastChange])
			}
			out = &s
			break
		}
	}
	return &t, out
}

var scpLike = regexp.MustCompile(`^(?:[^@/\s]+@)?([A-Za-z0-9.-]+):(.+)$`)

// DisplayAddress turns a remote URL into display form host[:port]/path; local paths, file:
// URLs and anything that doesn't fit the server's rule become nil.
func DisplayAddress(raw string) *string {
	raw = strings.TrimSpace(raw)
	var hostPort, p string
	switch {
	case strings.HasPrefix(raw, "https://"), strings.HasPrefix(raw, "http://"), strings.HasPrefix(raw, "ssh://"), strings.HasPrefix(raw, "git://"):
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return nil
		}
		hostPort, p = u.Host, u.Path
	case strings.HasPrefix(raw, "file:"), strings.HasPrefix(raw, "/"), strings.HasPrefix(raw, "."), strings.HasPrefix(raw, "~"):
		return nil
	default:
		m := scpLike.FindStringSubmatch(raw)
		if m == nil || strings.Contains(m[2], "\\") || len(m[1]) == 1 {
			return nil
		}
		hostPort, p = m[1], "/"+strings.TrimPrefix(m[2], "/")
	}
	p = strings.TrimRight(p, "/")
	p = strings.TrimSuffix(p, ".git")
	out := hostPort + p
	if utf8.RuneCountInString(out) > api.MaxProjectAddress || !api.AddressRE.MatchString(out) {
		return nil
	}
	return &out
}
