package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	gosync "sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/scan"
	"github.com/aiblewmymind/bridget-cli/internal/service"
	"github.com/aiblewmymind/bridget-cli/internal/state"
	bsync "github.com/aiblewmymind/bridget-cli/internal/sync"
)

var t0 = time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)

// fake is the loop's world: a clock that moves only when the loop sleeps, a folder, a server
// and the OS registration.
type fake struct {
	mu       gosync.Mutex
	now      time.Time
	ticks    int
	maxTicks int
	onTick   map[int]func() // run when the loop goes to sleep after tick n (0-based)
	jump     map[int]time.Duration

	cfg   config.Config
	st    state.State
	local map[string]scan.Stat
	head  string
	docs  string

	changesErr  func() error
	changesAt   []time.Time
	pass        func() (bsync.Report, error)
	passes      []time.Time
	health      []api.Conditions
	healthAt    []time.Time
	passOKs     int
	healthErr   error
	healthErrFn func(n int) error // per post (1-based); overrides healthErr
	snapshots   int
	lastHealth  []service.LastHealth
	uninstalls  int
	check       func() (UpdateCheck, error) // the release channel (nil: nothing newer)
	install     func(v string) (bool, error)
	updateCalls int      // channel checks
	installs    []string // install attempts
	exeChanged  func() bool
	stored      []string

	protected    []string
	readDir      func(string) error
	readDirCalls atomic.Int32
	probeTimeout bool
}

func newFake() *fake {
	f := &fake{
		now:      t0,
		maxTicks: 10,
		onTick:   map[int]func(){},
		jump:     map[int]time.Duration{},
		cfg:      config.Config{Folder: "/ctx", FolderID: "fid"},
		st:       state.New("fid"),
		local:    map[string]scan.Stat{"a.md": {Size: 1, MtimeNs: 1}},
		head:     "h1",
	}
	f.st.FolderID = "fid"
	return f
}

// syncAll is what a successful pass does to the state.
func (f *fake) syncAll() {
	f.st.HeadVersion = f.head
	f.st.Files = map[string]state.Entry{}
	for p, s := range f.local {
		f.st.Files[p] = state.Entry{Size: s.Size, MtimeNs: s.MtimeNs}
	}
}

func (f *fake) deps() Deps {
	return Deps{
		Now: func() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.now },
		Sleep: func(ctx context.Context, d time.Duration) error {
			f.mu.Lock()
			n := f.ticks
			f.ticks++
			f.mu.Unlock()
			if fn := f.onTick[n]; fn != nil {
				fn()
			}
			if n+1 >= f.maxTicks {
				return context.Canceled
			}
			f.mu.Lock()
			f.now = f.now.Add(d + f.jump[n])
			f.mu.Unlock()
			return nil
		},
		After: func(time.Duration) <-chan time.Time {
			if f.probeTimeout {
				return time.After(20 * time.Millisecond) // a blocked read loses; a quick one wins
			}
			return nil
		},
		LoadConfig: func() (config.Config, error) { return f.cfg, nil },
		LoadState: func(string) (state.State, error) {
			b, _ := json.Marshal(f.st)
			var s state.State
			_ = json.Unmarshal(b, &s)
			return s, nil
		},
		StoreDocumentsChangedAt: func(_ context.Context, _ string, v string) error {
			f.stored = append(f.stored, v)
			f.st.DocumentsChangedAt = v
			return nil
		},
		Changes: func(context.Context, string) (api.ChangesResp, error) {
			f.changesAt = append(f.changesAt, f.now)
			if f.changesErr != nil {
				if err := f.changesErr(); err != nil {
					return api.ChangesResp{}, err
				}
			}
			h, d := f.head, f.docs
			r := api.ChangesResp{HeadVersion: &h}
			if d != "" {
				r.DocumentsChangedAt = &d
			}
			return r, nil
		},
		Pass: func(context.Context) (bsync.Report, error) {
			f.passes = append(f.passes, f.now)
			if f.pass != nil {
				return f.pass()
			}
			f.syncAll()
			return bsync.Report{}, nil
		},
		Health: func(_ context.Context, _ string, b api.HealthBody) error {
			if b.Conditions == nil {
				panic("health without conditions")
			}
			f.health = append(f.health, *b.Conditions)
			f.healthAt = append(f.healthAt, f.now)
			if f.healthErrFn != nil {
				return f.healthErrFn(len(f.health))
			}
			return f.healthErr
		},
		SaveLastHealth: func(h service.LastHealth) error { f.lastHealth = append(f.lastHealth, h); return nil },
		CheckUpdate: func(context.Context) (UpdateCheck, error) {
			f.updateCalls++
			if f.check != nil {
				return f.check()
			}
			return UpdateCheck{}, nil
		},
		InstallUpdate: func(_ context.Context, v string) (bool, error) {
			f.installs = append(f.installs, v)
			if f.install != nil {
				return f.install(v)
			}
			return false, errors.New("no install in this test")
		},
		ExeChanged: func() bool { return f.exeChanged != nil && f.exeChanged() },
		Uninstall:  func() error { f.uninstalls++; return nil },
		PassOK:     func() { f.passOKs++ },
		Snapshot: func(context.Context, string, []string) (map[string]scan.Stat, error) {
			f.snapshots++
			out := map[string]scan.Stat{}
			for k, v := range f.local {
				out[k] = v
			}
			return out, nil
		},
		Protected: func(string) []string { return f.protected },
		ReadDir: func(root string) error {
			f.readDirCalls.Add(1)
			if f.readDir != nil {
				return f.readDir(root)
			}
			return nil
		},
	}
}

func (f *fake) run(t *testing.T) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- Run(context.Background(), f.deps()) }()
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("the loop wedged")
		return nil
	}
}

func minutes(ts []time.Time) []int {
	var out []int
	for _, x := range ts {
		out = append(out, int(x.Sub(t0)/time.Minute))
	}
	return out
}

func eqInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestNoChangeNoPass(t *testing.T) {
	f := newFake()
	if err := f.run(t); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if got := minutes(f.passes); !eqInts(got, []int{0}) {
		t.Fatalf("passes at %v, want only the start-up pass", got)
	}
	if len(f.changesAt) != 10 {
		t.Fatalf("change checks %d, want one per tick", len(f.changesAt))
	}
}

func TestLocalEditTriggersPass(t *testing.T) {
	f := newFake()
	f.onTick[3] = func() { f.local["a.md"] = scan.Stat{Size: 2, MtimeNs: 2} }
	f.onTick[6] = func() { f.local[".claude/x.md"] = scan.Stat{Size: 1, MtimeNs: 1} }
	f.run(t)
	if got := minutes(f.passes); !eqInts(got, []int{0, 4, 7}) {
		t.Fatalf("passes at %v", got)
	}
}

func TestRemoteHeadChangeTriggersPass(t *testing.T) {
	f := newFake()
	f.onTick[2] = func() { f.head = "h2" }
	f.onTick[5] = func() { f.docs = "2026-12-05T09:05:00Z" }
	f.run(t)
	if got := minutes(f.passes); !eqInts(got, []int{0, 3, 6}) {
		t.Fatalf("passes at %v", got)
	}
	if len(f.stored) != 1 || f.stored[0] != "2026-12-05T09:05:00Z" {
		t.Fatalf("documents stamp stored %v", f.stored)
	}
}

// A remote change a pass can't take in (the state's head doesn't move) must not run a pass
// every minute; a newer change still does.
func TestRemoteLeftoverDoesNotRetrigger(t *testing.T) {
	f := newFake()
	f.head = "h9"
	f.pass = func() (bsync.Report, error) { return bsync.Report{}, nil } // state untouched
	f.onTick[5] = func() { f.head = "h10" }
	f.run(t)
	if got := minutes(f.passes); !eqInts(got, []int{0, 6}) {
		t.Fatalf("passes at %v", got)
	}
}

func TestHourlyFullPass(t *testing.T) {
	f := newFake()
	f.maxTicks = 125
	f.run(t)
	if got := minutes(f.passes); !eqInts(got, []int{0, 60, 120}) {
		t.Fatalf("passes at %v", got)
	}
}

func TestWakeJumpTriggersPass(t *testing.T) {
	f := newFake()
	f.jump[3] = 40 * time.Minute // the computer slept
	f.jump[6] = 30 * time.Second // a slow tick is not a wake
	f.run(t)
	if got := minutes(f.passes); !eqInts(got, []int{0, 44}) {
		t.Fatalf("passes at %v", got)
	}
}

func TestStayStoppedUninstallsAndExitsZero(t *testing.T) {
	cases := map[string]func(f *fake){
		"401 from changes": func(f *fake) {
			f.changesErr = func() error { return &api.Error{Status: 401, Code: "signed_out"} }
		},
		"claim_held from changes": func(f *fake) {
			f.changesErr = func() error { return &api.Error{Status: 409, Code: "claim_held", Extra: map[string]any{}} }
		},
		"signed out pass": func(f *fake) {
			f.pass = func() (bsync.Report, error) { return bsync.Report{SignedOut: true}, nil }
		},
		"claim held pass": func(f *fake) {
			f.pass = func() (bsync.Report, error) {
				return bsync.Report{ClaimHeld: &bsync.ClaimInfo{Holder: "Other Mac"}}, nil
			}
		},
		"401 from health": func(f *fake) { f.healthErr = &api.Error{Status: 401, Code: "signed_out"} },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			setup(f)
			if err := f.run(t); err != nil {
				t.Fatalf("Run = %v, want nil (exit 0)", err)
			}
			if f.uninstalls != 1 {
				t.Fatalf("uninstalls %d", f.uninstalls)
			}
			if f.ticks != 0 {
				t.Fatalf("the loop went on for %d ticks", f.ticks)
			}
		})
	}
}

func TestNotLinkedUninstalls(t *testing.T) {
	f := newFake()
	d := f.deps()
	d.LoadConfig = func() (config.Config, error) { return config.Config{}, config.ErrNotLinked }
	if err := Run(context.Background(), d); err != nil || f.uninstalls != 1 {
		t.Fatalf("err %v uninstalls %d", err, f.uninstalls)
	}
}

func TestBlockedProbeSkipsTicksWithoutStacking(t *testing.T) {
	f := newFake()
	f.protected = []string{"Documents"}
	f.probeTimeout = true
	release := make(chan struct{})
	var once gosync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock) // never leave the blocked read behind, even when the test fails early
	f.readDir = func(string) error { <-release; return nil }
	var whileBlocked int32
	f.onTick[4] = func() {
		whileBlocked = f.readDirCalls.Load()
		unblock()
		time.Sleep(50 * time.Millisecond)
	}
	f.maxTicks = 7
	f.run(t)
	if whileBlocked != 1 {
		t.Fatalf("probe reads started over 5 blocked ticks: %d, want 1 (no stacking)", whileBlocked)
	}
	if got := minutes(f.passes); !eqInts(got, []int{5}) {
		t.Fatalf("passes at %v, want none while blocked, then one", got)
	}
	if len(f.health) < 2 || f.health[0].PermissionNeeded == nil || f.health[0].PermissionNeeded.Folders[0] != "Documents" {
		t.Fatalf("health %+v", f.health)
	}
	if f.health[len(f.health)-1].PermissionNeeded != nil {
		t.Fatalf("permission_needed still reported after the read succeeded: %+v", f.health)
	}
	if len(f.changesAt) != 2 {
		t.Fatalf("change checks %d while blocked, want none", len(f.changesAt))
	}
}

func TestPermissionDeniedReportsOnce(t *testing.T) {
	f := newFake()
	f.protected = []string{"Desktop"}
	f.readDir = func(string) error { return &fs.PathError{Op: "open", Path: "/x", Err: fs.ErrPermission} }
	f.run(t)
	if len(f.passes) != 0 {
		t.Fatalf("passes %v", f.passes)
	}
	if len(f.health) != 1 || f.health[0].PermissionNeeded == nil {
		t.Fatalf("health %+v, want one permission_needed report", f.health)
	}
	if f.lastHealth[0].Status != "permission_needed" {
		t.Fatalf("last health %+v", f.lastHealth)
	}
}

func TestBackoffCapsAt15Minutes(t *testing.T) {
	f := newFake()
	f.maxTicks = 70
	f.changesErr = func() error { return &api.Error{Status: 503, Code: "unavailable"} }
	f.run(t)
	if got := minutes(f.changesAt); !eqInts(got, []int{0, 1, 3, 7, 15, 30, 45, 60}) {
		t.Fatalf("change checks at %v", got)
	}
	if len(f.passes) != 0 {
		t.Fatalf("passes %v while offline", f.passes)
	}
}

func TestBackoffHonoursRetryAfter(t *testing.T) {
	f := newFake()
	f.maxTicks = 40
	f.changesErr = func() error {
		if len(f.changesAt) == 1 {
			return &api.Error{Status: 429, Code: "rate_limited", RetryAfter: 10 * time.Minute}
		}
		if len(f.changesAt) == 2 {
			return &api.Error{Status: 503, Code: "unavailable", RetryAfter: time.Hour}
		}
		return nil
	}
	f.run(t)
	if got := minutes(f.changesAt); len(got) < 3 || got[1] != 10 || got[2] != 25 {
		t.Fatalf("change checks at %v, want 10 then capped 15 later", got)
	}
}

func TestUnavailablePassBacksOff(t *testing.T) {
	f := newFake()
	f.pass = func() (bsync.Report, error) { return bsync.Report{Unavailable: true}, nil }
	f.run(t)
	if got := minutes(f.passes); !eqInts(got, []int{0, 1, 3, 7}) {
		t.Fatalf("passes at %v", got)
	}
	if len(f.health) != 0 {
		t.Fatal("no health after a pass that didn't run")
	}
}

func TestHealthAfterEachPass(t *testing.T) {
	f := newFake()
	f.onTick[2] = func() { f.head = "h2" }
	f.onTick[4] = func() { f.local["b.md"] = scan.Stat{Size: 1} }
	held := &api.HeldList{Paths: []string{"gone.md"}, Total: 1, Until: "2026-12-12T09:00:00Z"}
	n := 0
	f.pass = func() (bsync.Report, error) {
		n++
		f.syncAll()
		if n == 2 {
			return bsync.Report{Conditions: &api.Conditions{DeletesHeld: held}}, nil
		}
		return bsync.Report{}, nil
	}
	f.run(t)
	if len(f.passes) != 3 || len(f.health) != 3 {
		t.Fatalf("passes %d health %d", len(f.passes), len(f.health))
	}
	if b, _ := json.Marshal(f.health[0]); string(b) != "{}" {
		t.Fatalf("ok health is %s, want {}", b)
	}
	if f.health[1].DeletesHeld == nil || f.lastHealth[1].Status != "deletes_held" || !f.lastHealth[1].Sent {
		t.Fatalf("second health %+v / %+v", f.health[1], f.lastHealth[1])
	}
}

func TestFolderMissingErrorStillReports(t *testing.T) {
	f := newFake()
	f.pass = func() (bsync.Report, error) {
		return bsync.Report{Conditions: &api.Conditions{FolderMissing: &api.Reason{Reason: "missing"}}}, bsync.ErrFolderMismatch
	}
	f.run(t)
	if len(f.passes) != 1 || len(f.health) != 1 || f.health[0].FolderMissing == nil {
		t.Fatalf("passes %d health %+v", len(f.passes), f.health)
	}
}

func TestHealthTrimmedLongestFirstKeepingTotal(t *testing.T) {
	f := newFake()
	var paths []string
	for i := 0; i < 20; i++ {
		paths = append(paths, strings.Repeat(string(rune('a'+i)), 600+20*i)+".md")
	}
	f.pass = func() (bsync.Report, error) {
		f.syncAll()
		return bsync.Report{Conditions: &api.Conditions{DeletesHeld: &api.HeldList{Paths: paths, Total: 45, Until: "2026-12-12T09:00:00Z"}}}, nil
	}
	f.maxTicks = 1
	f.run(t)
	if len(f.health) != 1 {
		t.Fatalf("health %d", len(f.health))
	}
	b, _ := json.Marshal(f.health[0])
	if len(b) > HealthMaxBytes {
		t.Fatalf("health is %d bytes", len(b))
	}
	h := f.health[0].DeletesHeld
	if h.Total != 45 || len(h.Paths) == 0 || len(h.Paths) == 20 {
		t.Fatalf("total %d, %d paths kept", h.Total, len(h.Paths))
	}
	longestKept := 0
	for _, p := range h.Paths {
		longestKept = max(longestKept, len(p))
	}
	for _, p := range paths {
		kept := false
		for _, k := range h.Paths {
			kept = kept || k == p
		}
		if !kept && len(p) < longestKept {
			t.Fatalf("dropped a %d-char path while keeping a %d-char one", len(p), longestKept)
		}
	}
}

func TestHealth400NotRetried(t *testing.T) {
	f := newFake()
	f.healthErr = &api.Error{Status: 400, Code: "bad_request"}
	f.run(t)
	if len(f.health) != 1 {
		t.Fatalf("health posts %d, want 1 (a 400 is never retried)", len(f.health))
	}
	if len(f.changesAt) != 10 {
		t.Fatalf("the loop backed off after a 400: %d checks", len(f.changesAt))
	}
	if f.lastHealth[0].Sent {
		t.Fatal("a refused report is recorded as sent")
	}
}

func TestUpdateRequiredUpdatesAndRestarts(t *testing.T) {
	f := newFake()
	f.cfg.AutoUpdate = true
	f.check = func() (UpdateCheck, error) { return UpdateCheck{Latest: "2.0.0", Newer: f.updateCalls > 1}, nil }
	f.install = func(string) (bool, error) { return true, nil }
	f.changesErr = func() error { return &api.Error{Status: 426, Extra: map[string]any{"min_client_version": "2.0.0"}} }
	f.lastUpdateDue(t)
	if err := f.run(t); !errors.Is(err, ErrRestart) {
		t.Fatalf("Run = %v, want ErrRestart", err)
	}
	if f.uninstalls != 0 {
		t.Fatal("a restart must not uninstall")
	}
}

// lastUpdateDue makes the start-up daily check report nothing new, so the 426 handler runs
// its own check on a later tick.
func (f *fake) lastUpdateDue(t *testing.T) {
	t.Helper()
	inner := f.changesErr
	f.changesErr = func() error {
		if len(f.changesAt) == 1 {
			return nil
		}
		return inner()
	}
}

// Review Focus 5's loop half: a 426 with nothing installable (automatic updates on) reports
// update_available{required} with update_failed{no_release}, re-checks the channel every
// UpdateEvery, asks the server again only after RequiredHold, and runs no pass.
func TestUpdateRequiredWithoutUpdateWaitsDaily(t *testing.T) {
	f := newFake()
	f.cfg.AutoUpdate = true
	f.maxTicks = 1500
	f.changesErr = func() error { return &api.Error{Status: 426, Extra: map[string]any{"min_client_version": "2.0.0"}} }
	f.run(t)
	if want := checksIn(f.maxTicks); f.updateCalls != want {
		t.Fatalf("update checks %d in 25 h, want %d (every UpdateEvery)", f.updateCalls, want)
	}
	if got := minutes(f.changesAt); !eqInts(got, []int{0, 1440}) {
		t.Fatalf("change checks at %v", got)
	}
	if len(f.passes) != 0 || len(f.installs) != 0 {
		t.Fatalf("passes %d installs %v while nothing is installable", len(f.passes), f.installs)
	}
	h := f.health[0]
	if h.UpdateAvailable == nil || *h.UpdateAvailable != (api.UpdateAvailable{Version: "2.0.0", Required: true}) ||
		h.UpdateFailed == nil || h.UpdateFailed.ReasonCode != api.UpdateFailedNoRelease {
		t.Fatalf("health %+v", f.health)
	}
}

// No automatic updates, a newer version: nothing installs, and update_available{required:
// false} is in every health post (D4 revised).
func TestNewerVersionWithoutAutoUpdateIsReportedNotInstalled(t *testing.T) {
	f := newFake()
	f.maxTicks = 130
	f.check = func() (UpdateCheck, error) { return UpdateCheck{Latest: "1.9.0", Newer: true}, nil }
	if err := f.run(t); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v", err)
	}
	if len(f.installs) != 0 {
		t.Fatalf("installed %v without automatic updates", f.installs)
	}
	if len(f.health) < 3 {
		t.Fatalf("health posts %d", len(f.health))
	}
	for i, h := range f.health {
		if h.UpdateAvailable == nil || *h.UpdateAvailable != (api.UpdateAvailable{Version: "1.9.0"}) || h.UpdateFailed != nil {
			t.Fatalf("post %d: %+v", i, h)
		}
	}
	if got := topStatus(&f.health[len(f.health)-1]); got != "update_available" {
		t.Fatalf("status %q", got)
	}
	if len(f.passes) != 3 {
		t.Fatalf("passes %v: syncing goes on while an update is only available", minutes(f.passes))
	}
}

// Once the newer version is installed, the next daily check finds nothing newer and the
// condition goes.
func TestUpdateAvailableClearsWhenNothingNewer(t *testing.T) {
	f := newFake()
	f.maxTicks = 1500
	f.check = func() (UpdateCheck, error) { return UpdateCheck{Latest: "1.9.0", Newer: f.updateCalls == 1}, nil }
	f.run(t)
	last := f.health[len(f.health)-1]
	if last.UpdateAvailable != nil {
		t.Fatalf("still reported after the daily check found nothing newer: %+v", last)
	}
}

// Automatic updates, a newer version: it installs and the loop exits ExitRestart.
func TestNewerVersionWithAutoUpdateInstallsAndRestarts(t *testing.T) {
	f := newFake()
	f.cfg.AutoUpdate = true
	f.check = func() (UpdateCheck, error) { return UpdateCheck{Latest: "1.9.0", Newer: true}, nil }
	f.install = func(string) (bool, error) { return true, nil }
	if err := f.run(t); !errors.Is(err, ErrRestart) {
		t.Fatalf("Run = %v, want ErrRestart", err)
	}
	if len(f.installs) != 1 || f.installs[0] != "1.9.0" || len(f.passes) != 0 || len(f.health) != 0 {
		t.Fatalf("installs %v passes %d health %d", f.installs, len(f.passes), len(f.health))
	}
}

// A 426 without automatic updates: update_available{required: true} with the channel's
// version, hourly, with no other condition (stale ones dropped) and no other call.
func TestUpdateRequiredWithoutAutoReportsHourlyOnly(t *testing.T) {
	f := newFake()
	f.maxTicks = 300
	f.check = func() (UpdateCheck, error) { return UpdateCheck{Latest: "2.1.0", Newer: true}, nil }
	// A pass that would report holds, so a stale condition is there to drop.
	f.lastConds(t)
	f.changesErr = func() error {
		if len(f.changesAt) == 1 {
			return nil
		}
		return &api.Error{Status: 426, Extra: map[string]any{"min_client_version": "2.0.0"}}
	}
	f.run(t)
	if len(f.installs) != 0 {
		t.Fatalf("installed %v without automatic updates", f.installs)
	}
	// The first pass's report, then the 426 on the next change check (minute 1), then hourly.
	var reqAt []int
	for i, h := range f.health {
		if h.UpdateAvailable == nil || !h.UpdateAvailable.Required {
			continue
		}
		want := api.Conditions{UpdateAvailable: &api.UpdateAvailable{Version: "2.1.0", Required: true}}
		if b1, b2 := mustJSON(h), mustJSON(want); b1 != b2 {
			t.Fatalf("post %d: %s, want only %s", i, b1, b2)
		}
		reqAt = append(reqAt, minutes(f.healthAt[i : i+1])[0])
	}
	if !eqInts(reqAt, []int{1, 61, 121, 181, 241}) {
		t.Fatalf("required reports at %v, want hourly", reqAt)
	}
	if got := minutes(f.changesAt); !eqInts(got, []int{0, 1}) {
		t.Fatalf("change checks at %v: no other calls while a 426 holds", got)
	}
	if len(f.passes) != 1 {
		t.Fatalf("passes %v", minutes(f.passes))
	}
	if got := topStatus(&f.health[len(f.health)-1]); got != "update_available" {
		t.Fatalf("status %q", got)
	}
}

// A 426 whose channel can't be read sends the 426's min_client_version.
func TestUpdateRequiredFallsBackToMinVersion(t *testing.T) {
	f := newFake()
	f.maxTicks = 3
	f.check = func() (UpdateCheck, error) { return UpdateCheck{}, errors.New("offline") }
	f.changesErr = func() error { return &api.Error{Status: 426, Extra: map[string]any{"min_client_version": "2.0.0"}} }
	f.run(t)
	if len(f.health) != 1 || f.health[0].UpdateAvailable == nil || *f.health[0].UpdateAvailable != (api.UpdateAvailable{Version: "2.0.0", Required: true}) || f.health[0].UpdateFailed != nil {
		t.Fatalf("health %+v", f.health)
	}
}

// A 426 with no min_client_version, automatic updates on and nothing newer: no version to
// name, so neither update_available nor update_failed{no_release} goes out (the server would
// refuse an empty version).
func TestUpdateRequiredNoVersionSendsNoNoRelease(t *testing.T) {
	f := newFake()
	f.cfg.AutoUpdate = true
	f.maxTicks = 3
	f.changesErr = func() error { return &api.Error{Status: 426} }
	f.run(t)
	if len(f.health) != 1 || mustJSON(f.health[0]) != "{}" {
		t.Fatalf("health %+v", f.health)
	}
}

// A4: a 426 with automatic updates whose install fails posts update_failed{reason_code} and
// update_available{required: true}.
func TestUpdateRequiredAutoFailedApplyPostsBoth(t *testing.T) {
	f := newFake()
	f.cfg.AutoUpdate = true
	f.maxTicks = 3
	f.check = func() (UpdateCheck, error) { return UpdateCheck{Latest: "2.0.1", Newer: f.updateCalls > 1}, nil }
	f.install = func(v string) (bool, error) {
		return false, &UpdateFailure{Version: v, Code: api.UpdateFailedVerify, Reason: "the update failed its signature check"}
	}
	f.changesErr = func() error { return &api.Error{Status: 426, Extra: map[string]any{"min_client_version": "2.0.0"}} }
	f.lastUpdateDue(t)
	f.run(t)
	if len(f.installs) != 1 {
		t.Fatalf("installs %v", f.installs)
	}
	last := f.health[len(f.health)-1]
	want := api.Conditions{
		UpdateAvailable: &api.UpdateAvailable{Version: "2.0.1", Required: true},
		UpdateFailed:    &api.UpdateFailed{Version: "2.0.1", ReasonCode: api.UpdateFailedVerify, Reason: "the update failed its signature check"},
	}
	if mustJSON(last) != mustJSON(want) {
		t.Fatalf("health %s, want %s", mustJSON(last), mustJSON(want))
	}
}

// A5: the required version is the one a rollback refused: update_failed{crashed_after_update}
// with update_available{required: true}, with or without automatic updates, never installed.
func TestUpdateRequiredBannedVersion(t *testing.T) {
	for _, auto := range []bool{false, true} {
		f := newFake()
		f.cfg.AutoUpdate = auto
		f.maxTicks = 3
		f.check = func() (UpdateCheck, error) {
			return UpdateCheck{Latest: "2.0.0", Newer: true, BadVersion: "2.0.0"}, nil
		}
		f.changesErr = func() error { return &api.Error{Status: 426, Extra: map[string]any{"min_client_version": "2.0.0"}} }
		f.run(t)
		if len(f.installs) != 0 {
			t.Fatalf("auto=%v: installed the refused version %v", auto, f.installs)
		}
		last := f.health[len(f.health)-1]
		want := api.Conditions{
			UpdateAvailable: &api.UpdateAvailable{Version: "2.0.0", Required: true},
			UpdateFailed:    &api.UpdateFailed{Version: "2.0.0", ReasonCode: api.UpdateFailedCrashed, Reason: CrashReason},
		}
		if mustJSON(last) != mustJSON(want) {
			t.Fatalf("auto=%v: health %s, want %s", auto, mustJSON(last), mustJSON(want))
		}
	}
}

// A failed automatic install is retried after InstallRetryEvery, not at every check.
func TestDailySelfUpdate(t *testing.T) {
	f := newFake()
	f.cfg.AutoUpdate = true
	f.maxTicks = 1500
	f.check = func() (UpdateCheck, error) { return UpdateCheck{Latest: "1.9.0", Newer: true}, nil }
	f.install = func(v string) (bool, error) {
		return false, &UpdateFailure{Version: v, Code: api.UpdateFailedInstall, Reason: "the new Bridget didn't start"}
	}
	f.run(t)
	if f.updateCalls != checksIn(f.maxTicks) || len(f.installs) != 2 {
		t.Fatalf("checks %d installs %v, want %d checks and 2 installs (start, then a day later)", f.updateCalls, f.installs, checksIn(f.maxTicks))
	}
	var withFail int
	for _, h := range f.health {
		if h.UpdateFailed != nil && h.UpdateFailed.Version == "1.9.0" && h.UpdateFailed.ReasonCode == api.UpdateFailedInstall {
			withFail++
		}
		if h.UpdateAvailable != nil {
			t.Fatalf("automatic updates report update_failed, not update_available: %+v", h)
		}
	}
	if withFail == 0 || f.health[len(f.health)-1].UpdateFailed == nil {
		t.Fatalf("update_failed not carried in health: %+v", f.health)
	}
}

func TestDailySelfUpdateRestarts(t *testing.T) {
	f := newFake()
	f.cfg.AutoUpdate = true
	f.maxTicks = 1500
	f.check = func() (UpdateCheck, error) { return UpdateCheck{Latest: "1.9.0", Newer: f.updateCalls == 2}, nil }
	f.install = func(string) (bool, error) { return true, nil }
	if err := f.run(t); !errors.Is(err, ErrRestart) {
		t.Fatalf("Run = %v", err)
	}
	if want := int(UpdateEvery / Tick); f.ticks != want {
		t.Fatalf("restarted after %d ticks, want %d (the second check)", f.ticks, want)
	}
}

// checksIn is how many update checks a run of ticks one-minute ticks makes: one at start, then
// one every UpdateEvery.
func checksIn(ticks int) int { return ticks / int(UpdateEvery/Tick) }

// A hot fix: after 1.9.0 failed to install, 1.9.1 appears and installs at the next check.
func TestHotFixInstallsAfterFailedInstall(t *testing.T) {
	f := newFake()
	f.cfg.AutoUpdate = true
	f.maxTicks = 60
	f.check = func() (UpdateCheck, error) {
		if f.updateCalls <= 1 {
			return UpdateCheck{Latest: "1.9.0", Newer: true}, nil
		}
		return UpdateCheck{Latest: "1.9.1", Newer: true}, nil
	}
	f.install = func(v string) (bool, error) {
		if v == "1.9.0" {
			return false, &UpdateFailure{Version: v, Code: api.UpdateFailedInstall, Reason: "the new Bridget didn't start"}
		}
		return true, nil
	}
	if err := f.run(t); !errors.Is(err, ErrRestart) {
		t.Fatalf("Run = %v", err)
	}
	if strings.Join(f.installs, ",") != "1.9.0,1.9.1" || f.ticks != int(UpdateEvery/Tick) {
		t.Fatalf("installs %v after %d ticks", f.installs, f.ticks)
	}
}

// A6: the executable on disk changed (a manual `bridget update`): the hourly check exits
// ExitRestart.
func TestSwappedExecutableRestarts(t *testing.T) {
	f := newFake()
	f.maxTicks = 200
	f.exeChanged = func() bool { return f.ticks >= 90 }
	if err := f.run(t); !errors.Is(err, ErrRestart) {
		t.Fatalf("Run = %v, want ErrRestart", err)
	}
	if f.ticks != 120 {
		t.Fatalf("restarted after %d ticks, want 120 (the hourly check after the swap)", f.ticks)
	}
	if f.uninstalls != 0 {
		t.Fatal("a restart must not uninstall")
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// lastConds makes every pass report a held delete, a condition a 426 report must drop.
func (f *fake) lastConds(t *testing.T) {
	t.Helper()
	f.pass = func() (bsync.Report, error) {
		f.syncAll()
		return bsync.Report{Conditions: &api.Conditions{DeletesHeld: &api.HeldList{Paths: []string{"x.md"}, Total: 1, Until: "2026-12-12T09:00:00Z"}}}, nil
	}
}

func TestDisabledChecksHourly(t *testing.T) {
	f := newFake()
	f.maxTicks = 130
	f.changesErr = func() error { return &api.Error{Status: 403, Code: "disabled"} }
	f.run(t)
	if got := minutes(f.changesAt); !eqInts(got, []int{0, 60, 120}) {
		t.Fatalf("change checks at %v", got)
	}
}

func TestProRequiredReadOnlyPassesHourly(t *testing.T) {
	f := newFake()
	f.maxTicks = 70
	f.pass = func() (bsync.Report, error) {
		f.syncAll()
		return bsync.Report{Exec: bsyncReadOnly()}, nil
	}
	f.onTick[3] = func() { f.local["a.md"] = scan.Stat{Size: 9, MtimeNs: 9} }
	f.onTick[10] = func() { f.head = "h2" }
	f.run(t)
	if got := minutes(f.passes); !eqInts(got, []int{0, 60}) {
		t.Fatalf("passes at %v", got)
	}
	if len(f.changesAt) != 70 {
		t.Fatalf("change checks %d: they keep running for liveness", len(f.changesAt))
	}
	if f.snapshots != 2 {
		t.Fatalf("folder walks %d while read-only, want 2 (the first tick, then one before the hourly pass)", f.snapshots)
	}
}

func TestLockBusySkipsTick(t *testing.T) {
	f := newFake()
	n := 0
	f.pass = func() (bsync.Report, error) {
		n++
		if n == 1 {
			return bsync.Report{LockBusy: true}, nil
		}
		f.syncAll()
		return bsync.Report{}, nil
	}
	f.run(t)
	if got := minutes(f.passes); !eqInts(got, []int{0, 1}) {
		t.Fatalf("passes at %v", got)
	}
}

// Only 401 signed_out (api.IsSignedOut) stops the loop; another 401 backs off.
func TestOther401DoesNotUninstall(t *testing.T) {
	f := newFake()
	f.changesErr = func() error { return &api.Error{Status: 401, Code: "unauthorized"} }
	if err := f.run(t); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v", err)
	}
	if f.uninstalls != 0 {
		t.Fatal("a 401 without signed_out uninstalled the app")
	}
	if got := minutes(f.changesAt); !eqInts(got, []int{0, 1, 3, 7}) {
		t.Fatalf("change checks at %v, want a backoff", got)
	}
}

// A permission_needed report answered with signed_out stops the loop (Windows doesn't kill the
// process when the task is deleted).
func TestPermissionReportStopEndsRun(t *testing.T) {
	f := newFake()
	f.protected = []string{"Documents"}
	f.readDir = func(string) error { return fs.ErrPermission }
	f.healthErr = &api.Error{Status: 401, Code: "signed_out"}
	if err := f.run(t); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}
	if f.uninstalls != 1 || f.ticks != 0 {
		t.Fatalf("uninstalls %d ticks %d", f.uninstalls, f.ticks)
	}
}

// An undelivered report (5xx) is sent again on the next tick, without waiting for a pass.
func TestFailedHealthRetriedNextTick(t *testing.T) {
	f := newFake()
	f.healthErrFn = func(n int) error {
		if n <= 2 {
			return &api.Error{Status: 503, Code: "unavailable"}
		}
		return nil
	}
	f.run(t)
	if len(f.passes) != 1 {
		t.Fatalf("passes %v", f.passes)
	}
	if len(f.health) != 3 {
		t.Fatalf("health posts %d, want 3 (two failures, then delivered)", len(f.health))
	}
	if last := f.lastHealth[len(f.lastHealth)-1]; !last.Sent {
		t.Fatalf("last health %+v", last)
	}
	// Backoff between retries: post 1 at 0, retry at 1, then 2 minutes later.
	if got := minutes(f.healthAt); !eqInts(got, []int{0, 1, 3}) {
		t.Fatalf("health posts at %v", got)
	}
	// The health retry has its own clock: change checks keep their one-a-minute pace.
	if len(f.changesAt) != 10 {
		t.Fatalf("change checks at %v, want one per tick", minutes(f.changesAt))
	}
}

// A health outage doesn't delay a pass a change triggers, nor the change checks.
func TestHealthOutageDoesNotDelayTriggeredPass(t *testing.T) {
	f := newFake()
	f.healthErr = &api.Error{Status: 503, Code: "unavailable"}
	f.onTick[1] = func() { f.local["a.md"] = scan.Stat{Size: 2, MtimeNs: 2} }
	f.onTick[2] = func() { f.head = "h2" }
	f.run(t)
	if got := minutes(f.passes); !eqInts(got, []int{0, 2, 3}) {
		t.Fatalf("passes at %v, want 0 and then the minute after each change", got)
	}
	if len(f.changesAt) != 10 {
		t.Fatalf("change checks at %v, want one per tick", minutes(f.changesAt))
	}
	if f.passOKs != 3 {
		t.Fatalf("PassOK ran %d times, want once per completed pass", f.passOKs)
	}
}

// A check that finds nothing new is logged once, and again only when the latest version
// changes, so a check every UpdateEvery doesn't fill the log.
func TestNothingNewLoggedOnlyWhenItChanges(t *testing.T) {
	f := newFake()
	f.maxTicks = 30
	f.check = func() (UpdateCheck, error) {
		if f.updateCalls <= 3 {
			return UpdateCheck{Latest: "1.0.0"}, nil
		}
		return UpdateCheck{Latest: "1.0.1"}, nil
	}
	p := filepath.Join(t.TempDir(), "agent.log")
	d := f.deps()
	d.Log = OpenLog(p)
	done := make(chan error, 1)
	go func() { done <- Run(context.Background(), d) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("loop did not stop")
	}
	b, _ := os.ReadFile(p)
	if n := strings.Count(string(b), "update check: "); n != 2 {
		t.Fatalf("logged %d update checks, want 2 (1.0.0 once, 1.0.1 once):\n%s", n, b)
	}
}
