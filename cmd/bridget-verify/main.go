// Command bridget-verify checks a Bridget release: the Sigstore signature over release.json
// (identity, tag, transparency log, frozen trust root), the environment, the version, and the
// binary's sha256. Static, offline. Prints the verified version and exits 0, or exits 1.
//
//	bridget-verify --env <dev|prod> [--after <version>] release.json release.json.sigstore.json <binary>
package main

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/aiblewmymind/bridget-cli/internal/verify"
)

//go:embed VERSION trustroot
var assets embed.FS

func trustedRoot() ([]byte, error) {
	v, err := assets.ReadFile("VERSION")
	if err != nil {
		return nil, err
	}
	return assets.ReadFile("trustroot/v" + strings.TrimSpace(string(v)) + "/trusted_root.json")
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("bridget-verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	env := fs.String("env", "", "dev or prod")
	after := fs.String("after", "", "installed version; the release must be newer")
	repo := fs.String("repo", verify.DefaultRepo, "signing repository (tests only)")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if fs.NArg() != 3 || (*env != "dev" && *env != "prod") {
		fmt.Fprintln(stderr, "usage: bridget-verify --env <dev|prod> [--after <version>] release.json release.json.sigstore.json <binary>")
		return 1
	}
	man, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	bun, err := os.ReadFile(fs.Arg(1))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	tr, err := trustedRoot()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	m, err := verify.VerifyManifest(man, bun, verify.Policy{Env: *env, After: *after, Repo: *repo, TrustedRoot: tr})
	if err != nil {
		fmt.Fprintln(stderr, "refused:", err)
		return 1
	}
	bin := fs.Arg(2)
	want, ok := m.Files[filepath.Base(bin)]
	if !ok {
		fmt.Fprintln(stderr, "refused: the release doesn't list", filepath.Base(bin))
		return 1
	}
	f, err := os.Open(bin)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if hex.EncodeToString(h.Sum(nil)) != want {
		fmt.Fprintln(stderr, "refused: the program file doesn't match the signed release")
		return 1
	}
	fmt.Fprintln(stdout, m.Version)
	return 0
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
