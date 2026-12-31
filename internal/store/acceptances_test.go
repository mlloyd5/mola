package store

import (
	"path/filepath"
	"testing"
)

func TestAcceptances(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, run := range []string{"r1", "r2"} {
		if err := s.AddAcceptance(ctx, Acceptance{RunID: run, Ticket: "t-" + run, Commit: "abc", ProjectHead: "def", Reviewed: true}); err != nil {
			t.Fatal(err)
		}
	}
	if s.AddAcceptance(ctx, Acceptance{RunID: "r1"}) == nil {
		t.Error("a run was accepted twice")
	}
	if err := s.SettleAcceptance(ctx, "r1", AcceptanceLeft, "it changed"); err != nil {
		t.Fatal(err)
	}
	if err := s.SettleAcceptance(ctx, "r1", AcceptanceDone, ""); err != nil { // too late
		t.Fatal(err)
	}
	pending, err := s.PendingAcceptances(ctx)
	if err != nil || len(pending) != 1 || pending[0].RunID != "r2" || pending[0].Commit != "abc" || !pending[0].Reviewed || pending[0].State != AcceptancePending {
		t.Fatal(pending, err)
	}
	if a, err := s.Acceptance(ctx, "r1"); err != nil || a.State != AcceptanceLeft || a.Reason != "it changed" || a.SettledAt == "" {
		t.Fatal(a, err)
	}
	if a, err := s.Acceptance(ctx, "nope"); a != nil || err != nil {
		t.Fatal(a, err)
	}
}
