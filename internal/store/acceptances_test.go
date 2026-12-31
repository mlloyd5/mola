package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestAcceptances(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	finish := func(run string, a Acceptance) error {
		now := time.Now()
		r := &Run{ID: run, Flow: "f", EventID: run, Status: StatusRunning, StartedAt: now}
		if err := s.StartRun(ctx, r, ""); err != nil {
			t.Fatal(err)
		}
		r.Status, r.FinishedAt = StatusSucceeded, &now
		return s.Finalize(ctx, r, nil, false, &a)
	}
	for _, run := range []string{"r1", "r2"} {
		if err := finish(run, Acceptance{RunID: run, Ticket: "t-" + run, Commit: "abc", ProjectHead: "def", Reviewed: true}); err != nil {
			t.Fatal(err)
		}
	}
	// The run ends together with it or not at all, or nobody would know that
	// its ticket still has to follow.
	if finish("r3", Acceptance{RunID: "r1"}) == nil {
		t.Error("a run was accepted twice")
	}
	if r, err := s.LookupRun(ctx, "r3"); err != nil || r.Status != StatusRunning {
		t.Error(r, err)
	}
	if did, err := s.SettleAcceptance(ctx, "r1", AcceptanceLeft, "it changed"); err != nil || !did {
		t.Fatal(err)
	}
	if did, err := s.SettleAcceptance(ctx, "r1", AcceptanceDone, ""); err != nil || did { // too late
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
