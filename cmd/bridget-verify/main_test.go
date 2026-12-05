package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T, content string) (string, string, string) {
	dir := t.TempDir()
	m, _ := os.ReadFile("../../internal/verify/testdata/valid/release.json")
	b, _ := os.ReadFile("../../internal/verify/testdata/valid/release.json.sigstore.json")
	os.WriteFile(filepath.Join(dir, "release.json"), m, 0o644)
	os.WriteFile(filepath.Join(dir, "release.json.sigstore.json"), b, 0o644)
	bin := filepath.Join(dir, "bridget-linux-amd64")
	os.WriteFile(bin, []byte(content), 0o755)
	return filepath.Join(dir, "release.json"), filepath.Join(dir, "release.json.sigstore.json"), bin
}

func TestVerify_ExitCodes(t *testing.T) {
	m, b, bin := fixture(t, "hello")
	var out, errb bytes.Buffer
	if code := run([]string{"--env", "dev", "--repo", "aiblewmymind/bridget-sigstore-spike", m, b, bin}, &out, &errb); code != 0 || strings.TrimSpace(out.String()) != "0.0.2" {
		t.Fatalf("code %d out %q err %q", code, out.String(), errb.String())
	}
	// Default repo is bridget-cli: the spike's signature is refused.
	if code := run([]string{"--env", "dev", m, b, bin}, &out, &errb); code != 1 {
		t.Fatal("wrong identity must exit 1")
	}
	if code := run([]string{"--env", "staging", m, b, bin}, &out, &errb); code != 1 {
		t.Fatal("bad env must exit 1")
	}
	if code := run([]string{"--env", "dev", "--repo", "aiblewmymind/bridget-sigstore-spike", "--after", "0.0.2", m, b, bin}, &out, &errb); code != 1 {
		t.Fatal("not newer must exit 1")
	}
}

func TestFetch_BinaryHashMismatchRefused(t *testing.T) {
	m, b, bin := fixture(t, "tampered program")
	var out, errb bytes.Buffer
	if code := run([]string{"--env", "dev", "--repo", "aiblewmymind/bridget-sigstore-spike", m, b, bin}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "doesn't match") {
		t.Fatalf("code %d %s", code, errb.String())
	}
}

func TestEmbeddedRootLoads(t *testing.T) {
	if b, err := trustedRoot(); err != nil || len(b) < 1000 {
		t.Fatalf("%d %v", len(b), err)
	}
}
