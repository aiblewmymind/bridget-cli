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
