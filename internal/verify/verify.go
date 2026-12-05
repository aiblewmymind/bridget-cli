// Package verify checks a signed release manifest with Sigstore (keyless, public-good Fulcio
// and Rekor) against a frozen trusted root. Imported only by cmd/bridget-verify: bridget itself
// never links sigstore-go.
package verify

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/root"
	sv "github.com/sigstore/sigstore-go/pkg/verify"
)

// Issuer is the GitHub Actions OIDC issuer.
const Issuer = "https://token.actions.githubusercontent.com"

// BundleMediaType is the only bundle format accepted (cosign --new-bundle-format).
const BundleMediaType = "application/vnd.dev.sigstore.bundle.v0.3+json"

// DefaultRepo is the repository whose release workflow may sign.
const DefaultRepo = "aiblewmymind/bridget-cli"

type Policy struct {
	Env         string // "dev" | "prod": the manifest's env must equal it
	After       string // installed version; the manifest must be newer ("" = first install)
	Repo        string // owner/name; DefaultRepo when empty
	TrustedRoot []byte // the verifier version's frozen trusted_root.json
}

type Manifest struct {
	Version string            `json:"version"`
	Env     string            `json:"env"`
	Files   map[string]string `json:"files"`
}

var semver = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)$`)

// Newer reports a > b for x.y.z versions.
func Newer(a, b string) bool {
	pa, pb := semver.FindStringSubmatch(a), semver.FindStringSubmatch(b)
	if pa == nil || pb == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			return x > y
		}
	}
	return false
}

// SANPattern is the certificate identity a release must carry: the release workflow at the tag
// equal to "v" + version (C3: version bound by the signature).
func SANPattern(repo, version string) string {
	return `^https://github\.com/` + regexp.QuoteMeta(repo) + `/\.github/workflows/release\.yml@refs/tags/v` + regexp.QuoteMeta(version) + `$`
}

// VerifyManifest checks the bundle signs exactly these manifest bytes, from the release
// workflow at the matching tag, with a transparency-log entry, then applies env and version.
// Works offline: the bundle carries the inclusion proof.
func VerifyManifest(manifest, bundleJSON []byte, pol Policy) (Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		return m, fmt.Errorf("release manifest unreadable: %w", err)
	}
	if !semver.MatchString(m.Version) {
		return m, fmt.Errorf("release manifest has no valid version")
	}
	var head struct {
		MediaType string `json:"mediaType"`
	}
	if err := json.Unmarshal(bundleJSON, &head); err != nil || head.MediaType != BundleMediaType {
		return m, errors.New("unsupported bundle format")
	}
	repo := pol.Repo
	if repo == "" {
		repo = DefaultRepo
	}
	tr, err := root.NewTrustedRootFromJSON(pol.TrustedRoot)
	if err != nil {
		return m, fmt.Errorf("trusted root unreadable: %w", err)
	}
	var b bundle.Bundle
	if err := b.UnmarshalJSON(bundleJSON); err != nil {
		return m, fmt.Errorf("bundle unreadable: %w", err)
	}
	v, err := sv.NewVerifier(tr, sv.WithSignedCertificateTimestamps(1), sv.WithTransparencyLog(1), sv.WithObserverTimestamps(1))
	if err != nil {
		return m, err
	}
	id, err := sv.NewShortCertificateIdentity(Issuer, "", "", SANPattern(repo, m.Version))
	if err != nil {
		return m, err
	}
	if _, err := v.Verify(&b, sv.NewPolicy(sv.WithArtifact(bytes.NewReader(manifest)), sv.WithCertificateIdentity(id))); err != nil {
		return m, fmt.Errorf("signature refused: %w", err)
	}
	if m.Env != pol.Env {
		return m, fmt.Errorf("release is for %q, not %q", m.Env, pol.Env)
	}
	if pol.After != "" && !Newer(m.Version, pol.After) {
		return m, fmt.Errorf("release %s is not newer than %s", m.Version, pol.After)
	}
	if len(m.Files) == 0 {
		return m, errors.New("release manifest lists no files")
	}
	for name, sum := range m.Files {
		if !strings.HasPrefix(name, "bridget-") || len(sum) != 64 {
			return m, fmt.Errorf("release manifest entry %q is malformed", name)
		}
	}
	return m, nil
}
