// Package release finds, downloads and checks Bridget releases. Verification runs in the
// installed bridget-verify (checked against mcp's served pins before every use); bridget never
// links sigstore-go.
package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	osexec "os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/fsutil"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
)

// ErrCheck: the update couldn't be checked (exit 5, "Bridget couldn't check for an update just now.").
var ErrCheck = errors.New("Bridget couldn't check for an update just now.")

// Pins is mcp's verify-pins.json: {"version": "v1", "sha256": {"darwin_amd64": …}}.
type Pins struct {
	Version string            `json:"version"`
	SHA256  map[string]string `json:"sha256"`
}

var pinVersionRE = regexp.MustCompile(`^v[0-9]+$`)

// Client holds the HTTP client and the platform (overridable in tests).
type Client struct {
	HTTP   *http.Client
	GOOS   string
	GOARCH string
	// Run executes the verifier (tests replace it).
	Run func(ctx context.Context, name string, args ...string) ([]byte, error)
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 60 * time.Second}
}

func (c *Client) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if c.Run != nil {
		return c.Run(ctx, name, args...)
	}
	return osexec.CommandContext(ctx, name, args...).Output()
}

func exe(goos string) string {
	if goos == "windows" {
		return ".exe"
	}
	return ""
}

// VerifierPath is ~/.amplifiers/bin/bridget-verify[.exe].
func (c *Client) VerifierPath() string {
	return filepath.Join(paths.Bin(), "bridget-verify"+exe(c.GOOS))
}

func (c *Client) get(ctx context.Context, url string, max int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s: %d", url, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s: too large", url)
	}
	return b, nil
}

func sha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func fileSHA(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// EnsureVerifier returns a bridget-verify whose sha256 equals mcp's pin for this platform,
// downloading the pinned version from <base>verify/<version>/ when needed. A download that
// doesn't match the pin is deleted; the installed verifier is never touched then.
func (c *Client) EnsureVerifier(ctx context.Context, server, base string) (string, error) {
	b, err := c.get(ctx, strings.TrimRight(server, "/")+"/bridget/verify-pins.json", 64<<10)
	if err != nil {
		return "", ErrCheck
	}
	var pins Pins
	if json.Unmarshal(b, &pins) != nil || !pinVersionRE.MatchString(pins.Version) {
		return "", ErrCheck
	}
	key := c.GOOS + "_" + c.GOARCH
	pin := strings.ToLower(pins.SHA256[key])
	if len(pin) != 64 {
		return "", ErrCheck
	}
	dst := c.VerifierPath()
	if got, err := fileSHA(dst); err == nil && got == pin {
		return dst, nil
	}
	name := "bridget-verify-" + c.GOOS + "-" + c.GOARCH + exe(c.GOOS)
	data, err := c.get(ctx, base+"verify/"+pins.Version+"/"+name, 64<<20)
	if err != nil {
		return "", ErrCheck
	}
	if sha(data) != pin {
		return "", ErrCheck
	}
	if err := os.MkdirAll(paths.Bin(), 0o755); err != nil {
		return "", err
	}
	tmp := dst + ".new"
	if err := os.WriteFile(tmp, data, 0o755); err != nil {
		os.Remove(tmp)
		return "", err
	}
	if err := swap(tmp, dst, c.GOOS); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return dst, nil
}

// swap renames src over dst; on Windows a running dst is moved to *.old first.
func swap(src, dst, goos string) error {
	if goos == "windows" {
		old := strings.TrimSuffix(dst, ".exe") + ".old.exe"
		_ = os.Remove(old)
		if fsutil.Exists(dst) {
			if err := fsutil.Rename(dst, old); err != nil {
				return err
			}
		}
		if err := fsutil.Rename(src, dst); err != nil {
			_ = fsutil.Rename(old, dst)
			return err
		}
		return nil
	}
	return os.Rename(src, dst)
}

// Latest reads <base>latest.json.
func (c *Client) Latest(ctx context.Context, base string) (string, error) {
	b, err := c.get(ctx, base+"latest.json", 64<<10)
	if err != nil {
		return "", err
	}
	var l struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(b, &l); err != nil || l.Version == "" {
		return "", errors.New("latest.json unreadable")
	}
	return l.Version, nil
}

// Fetch downloads release.json, its bundle and this platform's binary into a fresh temp dir,
// runs the installed verifier, checks the verified version is the requested one, and moves
// the verified binary to dst. Any failure keeps nothing.
func (c *Client) Fetch(ctx context.Context, server, base, version, env, installed, dst string) error {
	verifier, err := c.EnsureVerifier(ctx, server, base)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "bridget-update-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	bin := "bridget-" + c.GOOS + "-" + c.GOARCH + exe(c.GOOS)
	for _, f := range []string{"release.json", "release.json.sigstore.json", bin} {
		data, err := c.get(ctx, base+version+"/"+f, 128<<20)
		if err != nil {
			return ErrCheck
		}
		if err := os.WriteFile(filepath.Join(dir, f), data, 0o644); err != nil {
			return err
		}
	}
	args := []string{"--env", env}
	if installed != "" {
		args = append(args, "--after", installed)
	}
	args = append(args, filepath.Join(dir, "release.json"), filepath.Join(dir, "release.json.sigstore.json"), filepath.Join(dir, bin))
	out, err := c.run(ctx, verifier, args...)
	if err != nil {
		return fmt.Errorf("the update failed its signature check")
	}
	if strings.TrimSpace(string(out)) != version {
		return fmt.Errorf("the update's signed version %q isn't %s", strings.TrimSpace(string(out)), version)
	}
	data, err := os.ReadFile(filepath.Join(dir, bin))
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(dst, data, 0o755)
}

// Install puts a verified new binary in place of the running one.
func Install(newPath, goos string) error {
	dst := filepath.Join(paths.Bin(), "bridget"+exe(goos))
	return swap(newPath, dst, goos)
}

// CleanupOld removes bridget.old.exe left by a Windows update (errors ignored).
func CleanupOld() { _ = os.Remove(filepath.Join(paths.Bin(), "bridget.old.exe")) }
