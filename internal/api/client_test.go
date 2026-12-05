package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/version"
)

func noSleep(context.Context, time.Duration) error { return nil }

func TestHeadersSentExactly(t *testing.T) {
	var got http.Header
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Write([]byte(`{"text":"hi"}`))
	}))
	defer ts.Close()
	c := New(ts.URL, "tok", "Claude Code", ts.Client())
	if _, err := c.Brief(context.Background(), "", ""); err != nil {
		t.Fatal(err)
	}
	if got.Get("Authorization") != "Bearer tok" || got.Get("X-Bridget-Client") != version.Version || got.Get("X-Bridget-Label") != "Claude Code" {
		t.Fatalf("headers: %v", got)
	}
	c2 := New(ts.URL, "tok", "", ts.Client())
	c2.Brief(context.Background(), "", "")
	if got.Get("X-Bridget-Label") != "Folder" {
		t.Fatal("default label must be Folder")
	}
}

func TestErrorTable(t *testing.T) {
	cases := []struct {
		status int
		body   string
		hdr    string
		check  func(error) bool
	}{
		{400, `{"error":"bad_request","field":"x"}`, "", func(e error) bool { x, _ := asErr(e); return x.Extra["field"] == "x" }},
		{401, `{"error":"signed_out"}`, "", IsSignedOut},
		{403, `{"error":"pro_required"}`, "", IsProRequired},
		{403, `{"error":"disabled"}`, "", IsDisabled},
		{404, `{"error":"not_found","what":"sync"}`, "", func(e error) bool { return IsNotFound(e, "sync") && !IsNotFound(e, "path") }},
		{409, `{"error":"mass_delete","count":37,"limit":20}`, "", func(e error) bool { c, l, ok := IsMassDelete(e); return ok && c == 37 && l == 20 }},
		{409, `{"error":"busy"}`, "", IsBusy},
		{409, `{"error":"claim_held","holder":"Alex's MacBook","last_seen_at":"2026-11-01T10:00:00Z","stale":true}`, "", func(e error) bool {
			h, ls, st, ok := IsClaimHeld(e)
			return ok && h == "Alex's MacBook" && st && ls.Year() == 2026
		}},
		{413, `{"error":"too_large","limit":50}`, "", IsTooLarge},
		{426, `{"error":"update_required","min_client_version":"0.2.0"}`, "", func(e error) bool { m, ok := IsUpdateRequired(e); return ok && m == "0.2.0" }},
		{503, `{"error":"unavailable"}`, "7", func(e error) bool { x, _ := asErr(e); return IsUnavailable(e) && x.RetryAfter == 7*time.Second }},
		{503, `{"error":"may_have_saved"}`, "", func(e error) bool { return IsMayHaveSaved(e) && !IsUnavailable(e) }},
		{503, `{"error":"retry"}`, "5", func(e error) bool { return IsRetry(e) && IsUnavailable(e) }},
	}
	for i, tc := range cases {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.hdr != "" {
					w.Header().Set("Retry-After", tc.hdr)
				}
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer ts.Close()
			c := New(ts.URL, "t", "", ts.Client())
			c.Sleep = noSleep
			_, err := c.Commit(context.Background(), "s", nil) // POST: never retried
			if err == nil || !tc.check(err) {
				t.Fatalf("status %d: err %v did not match", tc.status, err)
			}
		})
	}
}

func TestRateLimitRetriedThenSucceeds(t *testing.T) {
	var n int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&n, 1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
			w.Write([]byte(`{"error":"rate_limited"}`))
			return
		}
		w.Write([]byte(`{"text":"ok"}`))
	}))
	defer ts.Close()
	c := New(ts.URL, "t", "", ts.Client())
	var slept time.Duration
	c.Sleep = func(_ context.Context, d time.Duration) error { slept = d; return nil }
	txt, err := c.Brief(context.Background(), "", "")
	if err != nil || txt != "ok" || n != 2 || slept != time.Second {
		t.Fatalf("txt %q err %v calls %d slept %v", txt, err, n, slept)
	}
}

func TestCommit503NotRetried(t *testing.T) {
	var n int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&n, 1)
		w.WriteHeader(503)
		w.Write([]byte(`{"error":"unavailable"}`))
	}))
	defer ts.Close()
	c := New(ts.URL, "t", "", ts.Client())
	c.Sleep = noSleep
	if _, err := c.Commit(context.Background(), "s", nil); !IsUnavailable(err) || n != 1 {
		t.Fatalf("err %v calls %d", err, n)
	}
	n = 0
	c.State(context.Background(), false) // GET: one retry
	if n != 2 {
		t.Fatalf("GET 503 should retry once, calls %d", n)
	}
}

func TestNetworkErrorIsUnavailable(t *testing.T) {
	c := New("http://127.0.0.1:1", "t", "", nil)
	if _, err := c.Commit(context.Background(), "s", nil); !IsUnavailable(err) {
		t.Fatalf("got %v", err)
	}
}

func TestOther401NotSignedOut(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		w.Write([]byte(`{"error":"something_else"}`))
	}))
	defer ts.Close()
	c := New(ts.URL, "t", "", ts.Client())
	if _, err := c.Commit(context.Background(), "s", nil); IsSignedOut(err) {
		t.Fatal("a 401 with another code must not count as signed out")
	}
}

func TestProjectsFixture(t *testing.T) {
	b, err := os.ReadFile("testdata/projects.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		Cases []struct {
			Name        string   `json:"name"`
			Item        Project  `json:"item"`
			ClientSends *Project `json:"client_sends"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(b, &fx); err != nil {
		t.Fatal(err)
	}
	for _, c := range fx.Cases {
		got := CleanProjects([]Project{c.Item})
		if c.ClientSends == nil {
			if len(got) != 0 {
				t.Errorf("%s: want dropped, got %+v", c.Name, got)
			}
			continue
		}
		if len(got) != 1 || !reflect.DeepEqual(norm(got[0]), norm(*c.ClientSends)) {
			t.Errorf("%s: got %+v want %+v", c.Name, got, *c.ClientSends)
		}
	}
}

func norm(p Project) string { b, _ := json.Marshal(p); return string(b) }

// The reserve reply's upload_headers go on the PUT exactly as given; without them, Content-Type only.
func TestPutUploadSendsSignedHeaders(t *testing.T) {
	var got http.Header
	var gotLen int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, gotLen = r.Header.Clone(), r.ContentLength
	}))
	defer ts.Close()
	c := New(ts.URL, "tok", "", ts.Client())
	h := map[string]string{"content-type": "application/pdf", "cache-control": "private, max-age=0", "content-length": "3"}
	if err := c.PutUpload(context.Background(), ts.URL+"/up", "application/octet-stream", h, strings.NewReader("abc"), 3); err != nil {
		t.Fatal(err)
	}
	if got.Get("Content-Type") != "application/pdf" || got.Get("Cache-Control") != "private, max-age=0" || gotLen != 3 || got.Get("Authorization") != "" {
		t.Fatalf("headers %v len %d", got, gotLen)
	}
	if err := c.PutUpload(context.Background(), ts.URL+"/up", "image/png", nil, strings.NewReader("abc"), 3); err != nil || got.Get("Content-Type") != "image/png" {
		t.Fatalf("fallback: %v %v", err, got)
	}
	if err := c.PutUpload(context.Background(), ts.URL+"/up", "image/png", map[string]string{"Content-Length": "9"}, strings.NewReader("abc"), 3); err == nil {
		t.Fatal("a signed length that differs from the body must refuse")
	}
}
