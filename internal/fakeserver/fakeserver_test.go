package fakeserver

import (
	"context"
	"testing"

	"github.com/aiblewmymind/bridget-cli/internal/api"
)

func client(s *Server) *api.Client { return api.New(s.URL(), s.Token, "Test", s.HTTPClient()) }

func p(s string) *string { return &s }

func TestMerge3(t *testing.T) {
	base := "a\nb\nc\nd\ne\n"
	got, ok := Merge3(base, "A\nb\nc\nd\ne\n", "a\nb\nc\nd\nE\n")
	if !ok || got != "A\nb\nc\nd\nE\n" {
		t.Fatalf("got %q %v", got, ok)
	}
	if _, ok := Merge3(base, "a\nX\nc\nd\ne\n", "a\nY\nc\nd\ne\n"); ok {
		t.Fatal("same line edited differently must conflict")
	}
}

func TestStaleBaseMergesNonOverlapping(t *testing.T) {
	s := New()
	defer s.Close()
	base := s.SetFile("a.md", "1\n2\n3\n4\n5\n", "Me")
	s.SetFile("a.md", "1\n2\n3\n4\nFIVE\n", "ChatGPT")
	c := client(s)
	st, _ := c.State(context.Background(), false)
	r, err := c.Commit(context.Background(), st.SyncID, []api.Change{{Path: "a.md", Text: p("ONE\n2\n3\n4\n5\n"), BaseCommit: &base}})
	if err != nil || r.Results[0].Outcome != "merged" || *r.Results[0].Text != "ONE\n2\n3\n4\nFIVE\n" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestOverlapConflictCarriesCurrentAndAuthor(t *testing.T) {
	s := New()
	defer s.Close()
	base := s.SetFile("a.md", "x\n", "Me")
	s.SetFile("a.md", "server\n", "ChatGPT")
	c := client(s)
	st, _ := c.State(context.Background(), false)
	r, _ := c.Commit(context.Background(), st.SyncID, []api.Change{{Path: "a.md", Text: p("local\n"), BaseCommit: &base}})
	res := r.Results[0]
	if res.Outcome != "conflict" || res.Reason != "content" || *res.Current != "server\n" || *res.LastAuthor != "ChatGPT" {
		t.Fatalf("%+v", res)
	}
}

func TestDeletesOverGuardMassDelete(t *testing.T) {
	s := New()
	defer s.Close()
	s.GuardLimit = 2
	var base string
	for _, f := range []string{"a", "b", "c"} {
		base = s.SetFile(f, f, "Me")
	}
	c := client(s)
	st, _ := c.State(context.Background(), false)
	_, err := c.Commit(context.Background(), st.SyncID, []api.Change{{Path: "a", BaseCommit: &base}, {Path: "b", BaseCommit: &base}, {Path: "c", BaseCommit: &base}})
	if n, l, ok := api.IsMassDelete(err); !ok || n != 3 || l != 2 {
		t.Fatalf("got %v", err)
	}
}

func TestUnknownBaseIsBadBase(t *testing.T) {
	s := New()
	defer s.Close()
	c := client(s)
	st, _ := c.State(context.Background(), false)
	r, _ := c.Commit(context.Background(), st.SyncID, []api.Change{{Path: "a", Text: p("x"), BaseCommit: p("nope")}})
	if r.Results[0].Outcome != "refused" || r.Results[0].Reason != "bad_base" {
		t.Fatalf("%+v", r.Results[0])
	}
}

func TestNoWriteMergedAndRefusedPath(t *testing.T) {
	s := New()
	defer s.Close()
	base := s.SetFile("a.md", "1\n2\n3\n", "Me")
	s.SetFile("a.md", "1\n2\n3\n4\n", "ChatGPT") // head has an extra line
	c := client(s)
	st, _ := c.State(context.Background(), false)
	// local == base + nothing new except what head already has → merged with head's blob, no write
	r, _ := c.Commit(context.Background(), st.SyncID, []api.Change{{Path: "a.md", Text: p("1\n2\n3\n4\n"), BaseCommit: &base}, {Path: ".GIT./x", Text: p("x"), BaseCommit: nil}})
	if r.Results[0].Outcome != "unchanged" {
		t.Fatalf("equal text must be unchanged: %+v", r.Results[0])
	}
	if r.Results[1].Outcome != "refused" || r.Results[1].Reason != "path" {
		t.Fatalf("%+v", r.Results[1])
	}
}

func TestChangesAndHealth(t *testing.T) {
	s := New()
	defer s.Close()
	c := client(s)
	ctx := context.Background()
	const fid = "folderidfolderidfolderid0001"
	if _, err := c.Changes(ctx, fid); err == nil {
		t.Fatal("non-holder must get claim_held")
	} else if _, _, _, ok := api.IsClaimHeld(err); !ok {
		t.Fatal(err)
	}
	if _, err := c.FolderClaim(ctx, fid, false); err != nil {
		t.Fatal(err)
	}
	r, err := c.Changes(ctx, fid)
	if err != nil || r.HeadVersion != nil || r.DocumentsChangedAt != nil {
		t.Fatalf("%+v %v", r, err)
	}
	s.SetFile("a.md", "x", "AI")
	s.SetDoc("d.pdf", []byte("%PDF"), "application/pdf")
	r, _ = c.Changes(ctx, fid)
	if r.HeadVersion == nil || *r.HeadVersion != s.HeadID() || r.DocumentsChangedAt == nil {
		t.Fatalf("%+v", r)
	}
	if err := c.Health(ctx, fid, api.HealthBody{Conditions: &api.Conditions{StorageFull: &api.Empty{}}}); err != nil {
		t.Fatal(err)
	}
	if err := c.Health(ctx, fid, api.HealthBody{AgentOff: true}); err != nil {
		t.Fatal(err)
	}
	hs := s.HealthPosts(fid)
	if len(hs) != 2 || hs[0].Conditions == nil || hs[0].Conditions.StorageFull == nil || !hs[1].AgentOff {
		t.Fatalf("%+v", hs)
	}
	s.Pro = false // health is exempt from the Pro gate
	if err := c.Health(ctx, fid, api.HealthBody{}); err != nil {
		t.Fatal(err)
	}
	var many []string
	for i := 0; i < 21; i++ {
		many = append(many, "p.md")
	}
	err = c.Health(ctx, fid, api.HealthBody{Conditions: &api.Conditions{IcloudSkipped: &api.SkippedList{Paths: many, Total: 21}}})
	if e, ok := err.(*api.Error); !ok || e.Status != 400 {
		t.Fatalf("21 paths: %v", err)
	}
	s.HoldClaim(fid, "Other", false)
	if err := c.Health(ctx, fid, api.HealthBody{}); err == nil {
		t.Fatal("non-holder health must be refused")
	}
}

// The update conditions in Task 13's shape: update_available{version strict semver, required}
// and update_failed{version, reason_code enum, reason?}; /v1/health is exempt from the
// version gate.
func TestHealthUpdateConditions(t *testing.T) {
	s := New()
	defer s.Close()
	c := client(s)
	ctx := context.Background()
	const fid = "folderidfolderidfolderid0002"
	if _, err := c.FolderClaim(ctx, fid, false); err != nil {
		t.Fatal(err)
	}
	ok := &api.Conditions{
		UpdateAvailable: &api.UpdateAvailable{Version: "1.2.3", Required: true},
		UpdateFailed:    &api.UpdateFailed{Version: "1.2.3", ReasonCode: api.UpdateFailedCrashed},
	}
	s.MinClientVersion = "999.0.0" // this client is outdated
	if err := c.Health(ctx, fid, api.HealthBody{Conditions: ok}); err != nil {
		t.Fatalf("outdated client's health: %v", err)
	}
	if _, err := c.Changes(ctx, fid); err == nil {
		t.Fatal("outdated client's change check must get 426")
	} else if _, is := api.IsUpdateRequired(err); !is {
		t.Fatal(err)
	}
	for name, bad := range map[string]*api.Conditions{
		"v-prefixed version": {UpdateAvailable: &api.UpdateAvailable{Version: "v1.2.3"}},
		"prerelease":         {UpdateAvailable: &api.UpdateAvailable{Version: "1.2.3-rc1"}},
		"unknown code":       {UpdateFailed: &api.UpdateFailed{Version: "1.2.3", ReasonCode: "other"}},
		"no code":            {UpdateFailed: &api.UpdateFailed{Version: "1.2.3", Reason: "x"}},
	} {
		err := c.Health(ctx, fid, api.HealthBody{Conditions: bad})
		if e, isE := err.(*api.Error); !isE || e.Status != 400 {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
