package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestChangesSendsFolderAndParses(t *testing.T) {
	var gotPath, gotQuery string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.Query().Get("folder_id")
		w.Write([]byte(`{"head_version":"abc","documents_changed_at":null}`))
	}))
	defer ts.Close()
	c := New(ts.URL, "tok", "", ts.Client())
	r, err := c.Changes(context.Background(), "fid")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/api/context/sync/v1/changes" || gotQuery != "fid" {
		t.Fatalf("%s ?%s", gotPath, gotQuery)
	}
	if r.HeadVersion == nil || *r.HeadVersion != "abc" || r.DocumentsChangedAt != nil {
		t.Fatalf("%+v", r)
	}
}

func TestChangesClaimHeld(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(409)
		w.Write([]byte(`{"error":"claim_held","holder":"Alex's Mac","stale":false}`))
	}))
	defer ts.Close()
	c := New(ts.URL, "tok", "", ts.Client())
	_, err := c.Changes(context.Background(), "fid")
	if h, _, _, ok := IsClaimHeld(err); !ok || h != "Alex's Mac" {
		t.Fatalf("%v", err)
	}
}

func TestHealthBodies(t *testing.T) {
	var bodies []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		w.Write([]byte(`{"status":"ok"}`))
	}))
	defer ts.Close()
	c := New(ts.URL, "tok", "", ts.Client())
	ctx := context.Background()
	if err := c.Health(ctx, "fid", HealthBody{Unlinked: true}); err != nil {
		t.Fatal(err)
	}
	if err := c.Health(ctx, "fid", HealthBody{AgentOff: true}); err != nil {
		t.Fatal(err)
	}
	if err := c.Health(ctx, "fid", HealthBody{}); err != nil {
		t.Fatal(err)
	}
	if err := c.Health(ctx, "fid", HealthBody{Conditions: &Conditions{
		DocumentsHeld: &HeldList{Paths: []string{"a.pdf"}, Total: 1, Until: "2026-12-12T00:00:00Z"},
		StorageFull:   &Empty{},
		FolderMissing: &Reason{Reason: "emptied"},
	}}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`{"folder_id":"fid","unlinked":true}`,
		`{"agent":"off","folder_id":"fid"}`,
		`{"conditions":{},"folder_id":"fid"}`,
		`{"conditions":{"documents_held":{"paths":["a.pdf"],"total":1,"until":"2026-12-12T00:00:00Z"},"folder_missing":{"reason":"emptied"},"storage_full":{}},"folder_id":"fid"}`,
	}
	for i, w := range want {
		if bodies[i] != w {
			t.Fatalf("body %d: %s want %s", i, bodies[i], w)
		}
	}
	if err := c.Health(ctx, "fid", HealthBody{Unlinked: true, AgentOff: true}); err == nil {
		t.Fatal("two kinds at once must be refused before sending")
	}
	if len(bodies) != 4 {
		t.Fatal("refused body was sent")
	}
}

func TestHealthHeldPathsNeverNull(t *testing.T) {
	b, _ := json.Marshal(Conditions{IcloudSkipped: &SkippedList{Total: 3}})
	if string(b) != `{"icloud_skipped":{"paths":[],"total":3}}` {
		t.Fatal(string(b))
	}
}

func TestTrimConditions(t *testing.T) {
	long := strings.Repeat("x", 1025)
	var many []string
	for i := 0; i < 20; i++ {
		many = append(many, strings.Repeat(string(rune('a'+i)), 500+i*10))
	}
	c := &Conditions{
		DeletesHeld:   &HeldList{Paths: append([]string{long, "short.md"}, many[:10]...), Total: 40, Until: "2026-12-12T00:00:00Z"},
		IcloudSkipped: &SkippedList{Paths: many[10:], Total: 10},
	}
	TrimConditions(c, 12000)
	b, _ := json.Marshal(c)
	if len(b) > 12000 {
		t.Fatalf("still %d bytes", len(b))
	}
	for _, p := range append(c.DeletesHeld.Paths, c.IcloudSkipped.Paths...) {
		if len(p) > 1024 {
			t.Fatal("over-long path kept")
		}
	}
	if c.DeletesHeld.Total != 40 || c.IcloudSkipped.Total != 10 {
		t.Fatal("totals must be kept")
	}
	found := false
	for _, p := range c.DeletesHeld.Paths {
		if p == "short.md" {
			found = true
		}
	}
	if !found {
		t.Fatal("longest paths go first; the short one stays")
	}
	// The longest remaining path is no longer than any dropped one.
	for _, p := range c.IcloudSkipped.Paths {
		if p == many[19] {
			t.Fatal("the longest path must be dropped first")
		}
	}
	// Small conditions are left alone; more than 20 paths are capped.
	var p25 []string
	for i := 0; i < 25; i++ {
		p25 = append(p25, "p.md")
	}
	c2 := &Conditions{RemovalsHeld: &HeldList{Paths: p25, Total: 25, Until: "x"}}
	TrimConditions(c2, 12000)
	if len(c2.RemovalsHeld.Paths) != 20 || c2.RemovalsHeld.Total != 25 {
		t.Fatalf("%+v", c2.RemovalsHeld)
	}
}
