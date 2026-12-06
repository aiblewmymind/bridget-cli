package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/paths"
	"github.com/aiblewmymind/bridget-cli/internal/release"
)

// releaseWorld is a local release channel (never a real release server): latest.json names
// latest, and the release's platform binary is "program <latest>". The verifier is stubbed to
// accept it; the staged `version` run answers with stagedOut / stagedErr.
type releaseWorld struct {
	ts        *httptest.Server
	latest    string
	stagedOut string
	stagedErr error
	staged    int // `<staged> version` runs
	c         *release.Client
}

func newReleaseWorld(t *testing.T, latest string) *releaseWorld {
	t.Helper()
	t.Setenv("BRIDGET_HOME", t.TempDir())
	w := &releaseWorld{latest: latest}
	verifier := []byte("verifier")
	sum := sha256.Sum256(verifier)
	w.ts = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bridget/verify-pins.json":
			fmt.Fprintf(rw, `{"version":"v1","sha256":{"linux_amd64":"%s"}}`, hex.EncodeToString(sum[:]))
		case "/rel/dev/verify/v1/bridget-verify-linux-amd64":
			rw.Write(verifier)
		case "/rel/dev/latest.json":
			fmt.Fprintf(rw, `{"version":%q}`, w.latest)
		case "/rel/dev/" + w.latest + "/release.json", "/rel/dev/" + w.latest + "/release.json.sigstore.json":
			rw.Write([]byte("{}"))
		case "/rel/dev/" + w.latest + "/bridget-linux-amd64":
			rw.Write([]byte("program " + w.latest))
		default:
			http.NotFound(rw, r)
		}
	}))
	t.Cleanup(w.ts.Close)
	w.c = &release.Client{HTTP: w.ts.Client(), GOOS: "linux", GOARCH: "amd64",
		Run: func(context.Context, string, ...string) ([]byte, error) { return []byte(w.latest + "\n"), nil },
		RunStaged: func(context.Context, string) ([]byte, error) {
			w.staged++
			return []byte(w.stagedOut), w.stagedErr
		},
	}
	w.stagedOut = "bridget " + latest + " linux/amd64\n"
	if err := os.MkdirAll(paths.Bin(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(release.Installed("linux"), []byte("program 0.1.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *releaseWorld) cfg() config.Config {
	return config.Config{Server: w.ts.URL, Releases: w.ts.URL + "/rel/dev/", Env: "dev", Folder: "/ctx", FolderID: "fid"}
}

func (w *releaseWorld) updater(current string, now func() time.Time) *Updater {
	return &Updater{
		Release:   w.c,
		Config:    func() (config.Config, error) { return w.cfg(), nil },
		Current:   current,
		Installed: current,
		Now:       now,
		Restore:   func() error { return release.RestorePrevious("linux") },
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return string(b)
}

// runWithUpdater runs the fake loop with the real updater as its self-update.
func runWithUpdater(t *testing.T, f *fake, u *Updater) error {
	t.Helper()
	d := f.deps()
	d.CheckUpdate = func(ctx context.Context) (UpdateCheck, error) {
		f.updateCalls++
		return u.Check(ctx)
	}
	d.InstallUpdate = func(ctx context.Context, v string) (bool, error) {
		f.installs = append(f.installs, v)
		return u.Install(ctx, v)
	}
	d.PassOK = u.PassOK
	done := make(chan error, 1)
	go func() { done <- Run(context.Background(), d) }()
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("the loop wedged")
		return nil
	}
}

// An update installs through the shared path, keeps bridget.prev, records itself and the loop
// exits ExitRestart.
func TestSelfUpdateInstallsKeepsPrevAndRestarts(t *testing.T) {
	w := newReleaseWorld(t, "0.2.0")
	f := newFake()
	f.cfg.AutoUpdate = true
	u := w.updater("0.1.0", func() time.Time { return t0 })
	if err := runWithUpdater(t, f, u); !errors.Is(err, ErrRestart) {
		t.Fatalf("Run = %v, want ErrRestart", err)
	}
	if got := readFile(t, release.Installed("linux")); got != "program 0.2.0" {
		t.Fatalf("installed %q", got)
	}
	if got := readFile(t, release.Previous("linux")); got != "program 0.1.0" {
		t.Fatalf("bridget.prev %q", got)
	}
	if w.staged != 1 {
		t.Fatalf("staged version runs %d, want 1 before the swap", w.staged)
	}
	rec, err := LoadUpdateRecord()
	if err != nil || rec.Version != "0.2.0" || !rec.Updated.Equal(t0) || len(rec.Started) != 0 {
		t.Fatalf("record %+v %v", rec, err)
	}
	if len(f.passes) != 0 {
		t.Fatal("a pass ran before the restart")
	}
}

// A staged binary whose `version` fails (killed at exec, a bad signature) or reports another
// version is not installed, and the loop reports update_failed without restarting.
func TestSelfUpdateStagedVersionFailsNotInstalled(t *testing.T) {
	for name, mod := range map[string]func(w *releaseWorld){
		"killed at exec": func(w *releaseWorld) { w.stagedErr = errors.New("signal: killed") },
		"wrong version":  func(w *releaseWorld) { w.stagedOut = "bridget 0.1.9 linux/amd64\n" },
	} {
		t.Run(name, func(t *testing.T) {
			w := newReleaseWorld(t, "0.2.0")
			mod(w)
			f := newFake()
			f.cfg.AutoUpdate = true
			f.maxTicks = 2
			if err := runWithUpdater(t, f, w.updater("0.1.0", func() time.Time { return t0 })); !errors.Is(err, context.Canceled) {
				t.Fatalf("Run = %v, want no restart", err)
			}
			if got := readFile(t, release.Installed("linux")); got != "program 0.1.0" {
				t.Fatalf("installed %q", got)
			}
			if _, err := os.Stat(release.Previous("linux")); err == nil {
				t.Fatal("bridget.prev written for a refused update")
			}
			if rec, _ := LoadUpdateRecord(); rec.Version != "" {
				t.Fatalf("record %+v", rec)
			}
			if len(f.health) == 0 || f.health[0].UpdateFailed == nil || f.health[0].UpdateFailed.Version != "0.2.0" || f.health[0].UpdateFailed.ReasonCode != api.UpdateFailedInstall {
				t.Fatalf("health %+v", f.health)
			}
		})
	}
}

// Three starts of the new version within 10 minutes of its update, with no pass between,
// restore bridget.prev and set badVersion.
func TestThreeQuickStartsRollBack(t *testing.T) {
	w := newReleaseWorld(t, "0.2.0")
	now := t0
	clock := func() time.Time { return now }
	if ok, err := w.updater("0.1.0", clock).selfUpdateForTest(context.Background()); !ok || err != nil {
		t.Fatalf("update: %v %v", ok, err)
	}
	newBin := w.updater("0.2.0", clock) // the new binary, started by the OS
	for i, at := range []time.Duration{10 * time.Second, 30 * time.Second} {
		now = t0.Add(at)
		if bad, err := newBin.RecordStart(); bad != "" || err != nil {
			t.Fatalf("start %d rolled back: %q %v", i+1, bad, err)
		}
	}
	now = t0.Add(time.Minute)
	bad, err := newBin.RecordStart()
	if bad != "0.2.0" || err != nil {
		t.Fatalf("third start: %q %v", bad, err)
	}
	if got := readFile(t, release.Installed("linux")); got != "program 0.1.0" {
		t.Fatalf("installed after rollback %q", got)
	}
	rec, _ := LoadUpdateRecord()
	if rec.BadVersion != "0.2.0" || rec.Version != "" || len(rec.Started) != 0 {
		t.Fatalf("record %+v", rec)
	}
}

// A successful pass clears the start list, and starts past the window don't count.
func TestStartsClearedByPassOrWindow(t *testing.T) {
	t.Setenv("BRIDGET_HOME", t.TempDir())
	now := t0
	restores := 0
	u := &Updater{Current: "0.2.0", Now: func() time.Time { return now }, Restore: func() error { restores++; return nil }}
	SaveUpdateRecord(UpdateRecord{Version: "0.2.0", Updated: t0})
	for i := 1; i <= 5; i++ {
		now = t0.Add(time.Duration(i) * time.Minute)
		if bad, _ := u.RecordStart(); bad != "" {
			t.Fatalf("start %d rolled back despite passes between", i)
		}
		(&Updater{}).PassOK() // each process's first pass
	}
	SaveUpdateRecord(UpdateRecord{Version: "0.2.0", Updated: t0})
	for i := 1; i <= 3; i++ {
		now = t0.Add(CrashWindow + time.Duration(i)*time.Second)
		if bad, _ := u.RecordStart(); bad != "" {
			t.Fatalf("start %d past the window rolled back", i)
		}
	}
	if restores != 0 {
		t.Fatalf("restores %d", restores)
	}
	if rec, _ := LoadUpdateRecord(); rec.Version != "" || len(rec.Started) != 0 {
		t.Fatalf("a settled update still counts starts: %+v", rec)
	}
}

// Review Focus 5: after a rollback, Latest == badVersion is never installed again, even on a
// 426; the loop reports update_failed and keeps checking every UpdateEvery. A newer version installs.
func TestRolledBackNeverReinstallsBadVersion(t *testing.T) {
	w := newReleaseWorld(t, "0.2.0")
	os.WriteFile(release.Installed("linux"), []byte("program 0.1.0"), 0o755)
	SaveUpdateRecord(UpdateRecord{BadVersion: "0.2.0"})
	f := newFake()
	f.maxTicks = 1500
	f.changesErr = func() error {
		return &api.Error{Status: 426, Extra: map[string]any{"min_client_version": "0.2.0"}}
	}
	u := w.updater("0.1.0", func() time.Time { return t0 })
	if err := runWithUpdater(t, f, u); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want no restart", err)
	}
	if w.staged != 0 || readFile(t, release.Installed("linux")) != "program 0.1.0" {
		t.Fatalf("the bad version was fetched or installed (staged runs %d)", w.staged)
	}
	if want := checksIn(f.maxTicks); f.updateCalls != want {
		t.Fatalf("self-update ran %d times in 25 h, want %d (every UpdateEvery)", f.updateCalls, want)
	}
	if len(f.health) == 0 {
		t.Fatal("no health report")
	}
	for _, h := range f.health {
		if h.UpdateFailed == nil || h.UpdateFailed.Version != "0.2.0" || h.UpdateFailed.ReasonCode != api.UpdateFailedCrashed {
			t.Fatalf("health %+v", h)
		}
	}
	if last := f.health[len(f.health)-1]; last.UpdateAvailable == nil || *last.UpdateAvailable != (api.UpdateAvailable{Version: "0.2.0", Required: true}) {
		t.Fatalf("the 426 report lacks update_available{required}: %+v", last)
	}

	w.latest = "0.2.1"
	w.stagedOut = "bridget 0.2.1 linux/amd64\n"
	if ok, err := u.selfUpdateForTest(context.Background()); !ok || err != nil {
		t.Fatalf("a version newer than the bad one: %v %v", ok, err)
	}
	if got := readFile(t, release.Installed("linux")); got != "program 0.2.1" {
		t.Fatalf("installed %q", got)
	}
	if rec, _ := LoadUpdateRecord(); rec.BadVersion != "0.2.0" || rec.Version != "0.2.1" {
		t.Fatalf("record %+v", rec)
	}
}

// An unreadable record refuses to update rather than forget a bad version.
func TestUnreadableRecordRefusesUpdate(t *testing.T) {
	w := newReleaseWorld(t, "0.2.0")
	os.WriteFile(filepath.Join(paths.Root(), "agent-update.json"), []byte("{nope"), 0o600)
	ok, err := w.updater("0.1.0", nil).selfUpdateForTest(context.Background())
	if ok || err == nil || w.staged != 0 {
		t.Fatalf("updated %v err %v staged %d", ok, err, w.staged)
	}
}

// A6: the watch sees a binary swapped in place of the running one, and nothing else.
func TestExeWatch(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "bridget")
	os.WriteFile(p, []byte("program 0.1.0"), 0o755)
	changed := ExeWatch(p)
	if changed() {
		t.Fatal("unchanged file reported as changed")
	}
	os.Remove(p)
	if changed() {
		t.Fatal("a missing file (a swap in progress) is no change")
	}
	tmp := filepath.Join(dir, "bridget.new")
	os.WriteFile(tmp, []byte("program 0.2.0"), 0o755)
	os.Rename(tmp, p)
	if !changed() {
		t.Fatal("a swapped binary isn't seen")
	}
	if ExeWatch(filepath.Join(dir, "nothing"))() {
		t.Fatal("a watch on a missing file reports a change")
	}
}

// A failed signature check is verify_failed; nothing installs.
func TestInstallVerifyFailureCode(t *testing.T) {
	w := newReleaseWorld(t, "0.2.0")
	w.c.Run = func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("exit status 1") }
	ok, err := w.updater("0.1.0", nil).Install(context.Background(), "0.2.0")
	var uf *UpdateFailure
	if ok || !errors.As(err, &uf) || uf.Code != api.UpdateFailedVerify || uf.Version != "0.2.0" {
		t.Fatalf("updated %v err %v", ok, err)
	}
	if got := readFile(t, release.Installed("linux")); got != "program 0.1.0" {
		t.Fatalf("installed %q", got)
	}
}

// selfUpdateForTest is Check then Install, without the loop's consent check (config.AutoUpdate):
// tests only.
func (u *Updater) selfUpdateForTest(ctx context.Context) (bool, error) {
	c, err := u.Check(ctx)
	if err != nil || !c.Newer {
		return false, err
	}
	return u.Install(ctx, c.Latest)
}
