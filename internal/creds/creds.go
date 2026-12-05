// Package creds reads and writes the machine credential in git's "store" format
// (~/.amplifiers/credentials), shared with Plan 1's raw-git route.
package creds

import (
	"bufio"
	"errors"
	"net/url"
	"os"
	"strings"

	"github.com/aiblewmymind/bridget-cli/internal/fsutil"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
)

// ErrNoCredential means no line for the host exists.
var ErrNoCredential = errors.New("no credential for this host")

const user = "amplifiers"

// ParseExchange parses the /api/context/exchange answer:
// protocol=https\nhost=<h>\nusername=amplifiers\npassword=<t>\n\n
func ParseExchange(body string) (host, token string, err error) {
	for _, line := range strings.Split(body, "\n") {
		k, v, ok := strings.Cut(strings.TrimRight(line, "\r"), "=")
		if !ok {
			continue
		}
		switch k {
		case "host":
			host = v
		case "password":
			token = v
		}
	}
	if host == "" || token == "" {
		return "", "", errors.New("the sign-in answer was incomplete")
	}
	return host, token, nil
}

func lineFor(host, token string) string {
	u := url.URL{Scheme: "https", User: url.UserPassword(user, token), Host: host}
	return u.String()
}

func readLines() ([]string, error) {
	b, err := os.ReadFile(paths.Credentials())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	sc := bufio.NewScanner(strings.NewReader(string(b)))
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); l != "" {
			out = append(out, l)
		}
	}
	return out, sc.Err()
}

func hostOf(line string) (h string, tok string, ok bool) {
	u, err := url.Parse(line)
	if err != nil || u.User == nil {
		return "", "", false
	}
	p, _ := u.User.Password()
	return u.Host, p, true
}

func write(lines []string) error {
	data := strings.Join(lines, "\n")
	if data != "" {
		data += "\n"
	}
	return fsutil.WriteAtomic(paths.Credentials(), []byte(data), 0o600)
}

// Save upserts the line for host; other lines are kept.
func Save(host, token string) error {
	lines, err := readLines()
	if err != nil {
		return err
	}
	out := lines[:0:0]
	for _, l := range lines {
		if h, _, ok := hostOf(l); ok && h == host {
			continue
		}
		out = append(out, l)
	}
	out = append(out, lineFor(host, token))
	return write(out)
}

// Load returns the token stored for host.
func Load(host string) (string, error) {
	lines, err := readLines()
	if err != nil {
		return "", err
	}
	for _, l := range lines {
		if h, t, ok := hostOf(l); ok && h == host && t != "" {
			return t, nil
		}
	}
	return "", ErrNoCredential
}

// Remove deletes the line for host (missing is fine).
func Remove(host string) error {
	lines, err := readLines()
	if err != nil {
		return err
	}
	out := lines[:0:0]
	found := false
	for _, l := range lines {
		if h, _, ok := hostOf(l); ok && h == host {
			found = true
			continue
		}
		out = append(out, l)
	}
	if !found {
		return nil
	}
	return write(out)
}
