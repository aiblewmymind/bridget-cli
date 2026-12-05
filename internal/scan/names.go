package scan

import (
	"strings"
	"unicode/utf8"
)

var reserved = map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true}

// WindowsNameProblem reports a path Windows can't hold: reserved names (any extension),
// trailing dot or space, <>:"|?* or control characters, or a full path over 240 characters.
// Used for downloads on Windows only.
func WindowsNameProblem(p string) bool {
	if utf8.RuneCountInString(p) > 240 {
		return true
	}
	for _, c := range strings.Split(p, "/") {
		if c == "" {
			continue
		}
		if strings.HasSuffix(c, ".") || strings.HasSuffix(c, " ") {
			return true
		}
		for _, r := range c {
			if r < 32 || strings.ContainsRune(`<>:"|?*\`, r) {
				return true
			}
		}
		stem := strings.ToUpper(c)
		if i := strings.Index(stem, "."); i >= 0 {
			stem = stem[:i]
		}
		if reserved[stem] {
			return true
		}
		if len(stem) == 4 && (strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")) && stem[3] >= '1' && stem[3] <= '9' {
			return true
		}
	}
	return false
}
