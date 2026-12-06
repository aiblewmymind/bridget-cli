package classify

import (
	"testing"

	"github.com/aiblewmymind/bridget-cli/internal/state"
)

// Background holds: a held path produces no action and is listed as bg_held.
func TestClassify_FrozenHeldPathsDoNothing(t *testing.T) {
	p := build(tc{
		prev:  map[string]state.Entry{"gone.md": entry("x"), "kept.md": entry("y")},
		local: L(text("kept.md", "y")),
		srv:   srv(map[string]string{"gone.md": "x"}),
		in:    func(in *Input) { in.Frozen = map[string]bool{"gone.md": true, "kept.md": true} },
	})
	if p.Writes() != 0 || len(p.TextDeletes) != 0 || len(p.LocalDeletes) != 0 {
		t.Fatalf("%+v", p)
	}
	if len(p.Frozen) != 2 || p.Frozen[0] != (Skipped{"gone.md", "bg_held"}) || p.Frozen[1] != (Skipped{"kept.md", "bg_held"}) {
		t.Fatalf("%+v", p.Frozen)
	}
}

// Expired to_local holds are applied without counting toward local_mass_delete.
func TestClassify_ExpiredLocalNotCountedForGuard(t *testing.T) {
	prev := map[string]state.Entry{"a": entry("a"), "b": entry("b"), "c": entry("c")}
	local := L(text("a", "a"), text("b", "b"), text("c", "c"))
	s := srv(nil)
	s.DeleteGuard.Limit = 1
	p := build(tc{prev: prev, local: local, srv: s})
	if p.NeedsConfirm == nil || p.NeedsConfirm.Reason != "local_mass_delete" {
		t.Fatalf("%+v", p.NeedsConfirm)
	}
	p = build(tc{prev: prev, local: local, srv: s, in: func(in *Input) { in.ExpiredLocal = map[string]bool{"a": true, "b": true} }})
	if p.NeedsConfirm != nil || len(p.LocalDeletes) != 3 {
		t.Fatalf("%+v %v", p.NeedsConfirm, p.LocalDeletes)
	}
}
