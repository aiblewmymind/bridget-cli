package api

import (
	"fmt"
	"runtime"
	"strings"
)

// A path the server sends is joined to the linked folder, so one with a ".." (or empty, or
// absolute) part would read or write outside it. Git trees can't hold such paths, so one in a
// reply means a broken or hostile server: the whole reply is refused.

// SafePath reports whether p stays inside the folder once joined to it on this computer.
func SafePath(p string) bool { return safePath(p, runtime.GOOS) }

func safePath(p, goos string) bool {
	if p == "" || strings.ContainsRune(p, 0) {
		return false
	}
	if goos == "windows" {
		p = strings.ReplaceAll(p, `\`, "/")
		if len(p) >= 2 && p[1] == ':' { // drive letter: C:/x or drive-relative c:x
			return false
		}
	}
	for _, seg := range strings.Split(p, "/") {
		switch {
		case seg == "" || seg == "." || seg == "..":
			return false
		case goos == "windows" && strings.Trim(seg, ". ") == "":
			return false // Windows drops trailing dots and spaces, so "... " acts like ".."
		}
	}
	return true
}

func checkPaths(paths ...string) error {
	for _, p := range paths {
		if !SafePath(p) {
			return &Error{Status: 200, Code: "unsafe_path", Message: fmt.Sprintf("stopped: the server sent a file path outside your folder (%q)", p)}
		}
	}
	return nil
}

func (r StateResp) paths() []string {
	out := append([]string{}, r.ServerOwned...)
	for _, f := range r.Files {
		out = append(out, f.Path)
	}
	for _, d := range r.Documents {
		out = append(out, d.Path)
	}
	return out
}

func (r ReadResp) paths() []string {
	out := make([]string, 0, len(r.Items))
	for _, it := range r.Items {
		out = append(out, it.Path)
	}
	return out
}

func (r CommitResp) paths() []string {
	out := make([]string, 0, len(r.Results))
	for _, res := range r.Results {
		out = append(out, res.Path)
	}
	return out
}

func (r DownloadResp) paths() []string {
	out := make([]string, 0, len(r.Items))
	for _, it := range r.Items {
		out = append(out, it.Path)
	}
	return out
}

// optional: ReadAt and Finalize replies may omit their path.
func optional(p string) []string {
	if p == "" {
		return nil
	}
	return []string{p}
}
