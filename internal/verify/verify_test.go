package verify

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

const spikeRepo = "aiblewmymind/bridget-sigstore-spike"

func load(t *testing.T, dir string) ([]byte, []byte) {
	m, err := os.ReadFile("testdata/" + dir + "/release.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("testdata/" + dir + "/release.json.sigstore.json")
	if err != nil {
		t.Fatal(err)
	}
	return m, b
}

func rootBytes(t *testing.T, name string) []byte {
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func pol(t *testing.T) Policy {
	return Policy{Env: "dev", Repo: spikeRepo, TrustedRoot: rootBytes(t, "trusted_root.json")}
}

func TestVerify_ValidBundle(t *testing.T) {
	m, b := load(t, "valid")
	got, err := VerifyManifest(m, b, pol(t))
	if err != nil || got.Version != "0.0.2" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestVerify_LegacyBundleRefused(t *testing.T) {
	m, b := load(t, "legacy")
	if _, err := VerifyManifest(m, b, pol(t)); err == nil || !strings.Contains(err.Error(), "unsupported bundle format") {
		t.Fatalf("got %v", err)
	}
}

func TestVerify_StaleRootRefused(t *testing.T) {
	m, b := load(t, "valid")
	for _, r := range []string{"root-notlog.json", "root-caexpired.json"} {
		p := pol(t)
		p.TrustedRoot = rootBytes(t, r)
		if _, err := VerifyManifest(m, b, p); err == nil {
			t.Errorf("%s: a stale root must fail closed", r)
		}
	}
}

func TestVerify_WrongIdentityRefused(t *testing.T) {
	m, b := load(t, "valid")
	p := pol(t)
	p.Repo = "aiblewmymind/bridget-cli" // another repo
	if _, err := VerifyManifest(m, b, p); err == nil {
		t.Error("other repo accepted")
	}
	m, b = load(t, "otherworkflow")
	if _, err := VerifyManifest(m, b, pol(t)); err == nil {
		t.Error("other workflow accepted")
	}
	m, b = load(t, "branch")
	if _, err := VerifyManifest(m, b, pol(t)); err == nil {
		t.Error("branch ref accepted")
	}
}

func TestVerify_TagVersionMismatchRefused(t *testing.T) {
	// The SAN must name the tag v<manifest version>: the valid bundle (tag v0.0.2) can't vouch
	// for a manifest saying 0.0.3, and the pattern for one version never matches another tag.
	if pat := SANPattern("a/b", "0.0.3"); strings.Contains(pat, "0.0.2") || !strings.HasSuffix(pat, `v0\.0\.3$`) {
		t.Fatal(pat)
	}
	m, b := load(t, "valid")
	var mm map[string]any
	json.Unmarshal(m, &mm)
	mm["version"] = "0.0.3"
	m2, _ := json.Marshal(mm)
	if _, err := VerifyManifest(m2, b, pol(t)); err == nil {
		t.Fatal("changed version accepted")
	}
}

func TestVerify_WrongEnvRefused(t *testing.T) {
	m, b := load(t, "valid")
	p := pol(t)
	p.Env = "prod"
	if _, err := VerifyManifest(m, b, p); err == nil || !strings.Contains(err.Error(), "not \"prod\"") {
		t.Fatalf("got %v", err)
	}
}

func TestVerify_NotNewerRefused(t *testing.T) {
	m, b := load(t, "valid")
	p := pol(t)
	for _, after := range []string{"0.0.2", "0.0.3", "1.0.0"} {
		p.After = after
		if _, err := VerifyManifest(m, b, p); err == nil {
			t.Errorf("after %s accepted", after)
		}
	}
	p.After = "0.0.1"
	if _, err := VerifyManifest(m, b, p); err != nil {
		t.Errorf("newer refused: %v", err)
	}
}

func TestVerify_NoTlogEntryRefused(t *testing.T) {
	m, b := load(t, "valid")
	var bb map[string]any
	json.Unmarshal(b, &bb)
	vm := bb["verificationMaterial"].(map[string]any)
	vm["tlogEntries"] = []any{}
	b2, _ := json.Marshal(bb)
	if _, err := VerifyManifest(m, b2, pol(t)); err == nil {
		t.Fatal("no tlog entry accepted")
	}
}

func TestVerify_TamperedManifestRefused(t *testing.T) {
	m, b := load(t, "valid")
	m2 := []byte(strings.Replace(string(m), "2cf24d", "3cf24d", 1))
	if _, err := VerifyManifest(m2, b, pol(t)); err == nil {
		t.Fatal("tampered manifest accepted")
	}
}
