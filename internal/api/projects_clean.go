package api

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// AddressRE is the server's display-form rule for a project address.
var AddressRE = regexp.MustCompile(`^[A-Za-z0-9.-]+(:[0-9]{1,5})?(/[^\s@?#]*)?$`)

const (
	MaxProjects          = 100
	MaxProjectPath       = 300
	MaxProjectAddress    = 200
	MaxProjectLastChange = 80
)

// CleanProjects applies the server's rules to each item so the list is never refused for one
// bad field: last_change loses CR/LF and control characters and is cut to 80 code points; an
// invalid address becomes null; an item whose path is over 300 code points or holds CR/LF is
// dropped from the list (the folder is still skipped locally). Lengths are Unicode code points.
func CleanProjects(ps []Project) []Project {
	out := make([]Project, 0, len(ps))
	for _, p := range ps {
		if utf8.RuneCountInString(p.Path) > MaxProjectPath || strings.ContainsAny(p.Path, "\r\n") || p.Path == "" {
			continue
		}
		q := p
		if q.Address != nil {
			a := *q.Address
			if utf8.RuneCountInString(a) > MaxProjectAddress || !AddressRE.MatchString(a) {
				q.Address = nil
			}
		}
		if q.LastChange != nil {
			m := strings.Map(func(r rune) rune {
				if r == '\r' || r == '\n' || unicode.IsControl(r) {
					return -1
				}
				return r
			}, *q.LastChange)
			if utf8.RuneCountInString(m) > MaxProjectLastChange {
				m = string([]rune(m)[:MaxProjectLastChange])
			}
			q.LastChange = &m
		}
		out = append(out, q)
		if len(out) == MaxProjects {
			break
		}
	}
	return out
}
