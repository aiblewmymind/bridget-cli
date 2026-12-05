package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiblewmymind/bridget-cli/internal/paths"
)

func hexsha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

type world struct {
	ts       *httptest.Server
	files    map[string][]byte
	pinsBody string
	c        *Client
	ran      [][]string
	out      string
}

func newWorld(t *testing.T, verifier []byte) *world {
	t.Setenv("BRIDGET_HOME", t.TempDir())
	w := &world{files: map[string][]byte{}}
	w.files["/rel/dev/verify/v2/bridget-verify-linux-amd64"] = verifier
	w.pinsBody = fmt.Sprintf(`{"version":"v2","sha256":{"linux_amd64":"%s"}}`, hexsha(verifier))
	w.ts = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bridget/verify-pins.json" {
			if w.pinsBody == "" {
				http.Error(rw, "down", 503)
				return
			}
			rw.Write([]byte(w.pinsBody))
			return
		}
		b, ok := w.files[r.URL.Path]
		if !ok {
			http.NotFound(rw, r)
			return
		}
		rw.Write(b)
	}))
	t.Cleanup(w.ts.Close)
	w.c = &Client{HTTP: w.ts.Client(), GOOS: "linux", GOARCH: "amd64", Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		w.ran = append(w.ran, append([]string{name}, args...))
		if w.out == "" {
			return nil, fmt.Errorf("exit 1")
		}
		return []byte(w.out + "\n"), nil
	}}
	return w
}

func (w *world) base() string { return w.ts.URL + "/rel/dev/" }

func TestEnsureVerifier_UsesInstalledWhenPinMatches(t *testing.T) {
	w := newWorld(t, []byte("verifier v2"))
	os.MkdirAll(paths.Bin(), 0o755)
	os.WriteFile(w.c.VerifierPath(), []byte("verifier v2"), 0o755)
	delete(w.files, "/rel/dev/verify/v2/bridget-verify-linux-amd64") // must not be needed
	p, err := w.c.EnsureVerifier(context.Background(), w.ts.URL, w.base())
	if err != nil || p != w.c.VerifierPath() {
		t.Fatalf("%s %v", p, err)
	}
}

func TestEnsureVerifier_DownloadsNewVersion(t *testing.T) {
	w := newWorld(t, []byte("verifier v2"))
	os.MkdirAll(paths.Bin(), 0o755)
	os.WriteFile(w.c.VerifierPath(), []byte("verifier v1"), 0o755)
	if _, err := w.c.EnsureVerifier(context.Background(), w.ts.URL, w.base()); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(w.c.VerifierPath()); string(b) != "verifier v2" {
		t.Fatal(string(b))
	}
}

func TestEnsureVerifier_PinMismatchRefused(t *testing.T) {
	w := newWorld(t, []byte("verifier v2"))
	w.files["/rel/dev/verify/v2/bridget-verify-linux-amd64"] = []byte("evil")
	os.MkdirAll(paths.Bin(), 0o755)
	os.WriteFile(w.c.VerifierPath(), []byte("verifier v1"), 0o755)
	if _, err := w.c.EnsureVerifier(context.Background(), w.ts.URL, w.base()); err != ErrCheck {
		t.Fatalf("want ErrCheck, got %v", err)
	}
	if b, _ := os.ReadFile(w.c.VerifierPath()); string(b) != "verifier v1" {
		t.Fatal("installed verifier must stay byte-identical")
	}
	if _, err := os.Stat(w.c.VerifierPath() + ".new"); err == nil {
		t.Fatal("download kept")
	}
}

func TestEnsureVerifier_FailuresExit5(t *testing.T) {
	cases := map[string]func(w *world){
		"mcp down":  func(w *world) { w.pinsBody = "" },
		"malformed": func(w *world) { w.pinsBody = "{not json" },
		"platform missing": func(w *world) {
			w.pinsBody = `{"version":"v2","sha256":{"darwin_arm64":"` + strings.Repeat("a", 64) + `"}}`
		},
		"download 404": func(w *world) { delete(w.files, "/rel/dev/verify/v2/bridget-verify-linux-amd64") },
	}
	for name, mod := range cases {
		w := newWorld(t, []byte("verifier v2"))
		mod(w)
		if _, err := w.c.EnsureVerifier(context.Background(), w.ts.URL, w.base()); err != ErrCheck {
			t.Errorf("%s: %v", name, err)
		}
	}
	if ErrCheck.Error() != "Bridget couldn't check for an update just now." {
		t.Fatal("exact copy")
	}
}

func TestFetch_RunsInstalledVerifier(t *testing.T) {
	w := newWorld(t, []byte("verifier v2"))
	w.files["/rel/dev/0.2.0/release.json"] = []byte("{}")
	w.files["/rel/dev/0.2.0/release.json.sigstore.json"] = []byte("{}")
	w.files["/rel/dev/0.2.0/bridget-linux-amd64"] = []byte("new program")
	w.out = "0.2.0"
	dst := filepath.Join(t.TempDir(), "bridget.new")
	if err := w.c.Fetch(context.Background(), w.ts.URL, w.base(), "0.2.0", "dev", "0.1.0", dst); err != nil {
		t.Fatal(err)
	}
	if len(w.ran) != 1 || w.ran[0][0] != w.c.VerifierPath() || w.ran[0][1] != "--env" || w.ran[0][2] != "dev" || w.ran[0][3] != "--after" || w.ran[0][4] != "0.1.0" {
		t.Fatalf("%v", w.ran)
	}
	if b, _ := os.ReadFile(dst); string(b) != "new program" {
		t.Fatal(string(b))
	}
}

func TestFetch_LatestVersionMismatchRefused(t *testing.T) {
	w := newWorld(t, []byte("verifier v2"))
	w.files["/rel/dev/0.2.0/release.json"] = []byte("{}")
	w.files["/rel/dev/0.2.0/release.json.sigstore.json"] = []byte("{}")
	w.files["/rel/dev/0.2.0/bridget-linux-amd64"] = []byte("x")
	w.out = "0.1.9" // the signed manifest names another version
	dst := filepath.Join(t.TempDir(), "bridget.new")
	if err := w.c.Fetch(context.Background(), w.ts.URL, w.base(), "0.2.0", "dev", "", dst); err == nil {
		t.Fatal("mismatch accepted")
	}
	if _, err := os.Stat(dst); err == nil {
		t.Fatal("binary kept")
	}
	w.out = ""
	if err := w.c.Fetch(context.Background(), w.ts.URL, w.base(), "0.2.0", "dev", "", dst); err == nil {
		t.Fatal("verifier failure accepted")
	}
}

func TestUpdate_WindowsSwap(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "bridget.exe")
	os.WriteFile(dst, []byte("old running"), 0o755)
	src := filepath.Join(dir, "bridget.new.exe")
	os.WriteFile(src, []byte("new"), 0o755)
	if err := swap(src, dst, "windows"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "new" {
		t.Fatal(string(b))
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "bridget.old.exe")); string(b) != "old running" {
		t.Fatal("old binary kept aside for the next run to delete")
	}
}

func TestBridgetHasNoSigstoreDependency(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "github.com/aiblewmymind/bridget-cli/cmd/bridget").Output()
	if err != nil {
		t.Skip("go list unavailable:", err)
	}
	if strings.Contains(string(out), "github.com/sigstore/") {
		t.Fatal("cmd/bridget must not link sigstore-go")
	}
}
