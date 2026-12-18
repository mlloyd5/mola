package ticketdb

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/ticket"
)

// TestSourceOperatorActions runs the operator's decisions in internal/ticket
// against the native source, with the expectations of its fake-source tests.
func TestSourceOperatorActions(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	var src ticket.Source = s.Source()
	p := &config.Project{Tickets: config.Tickets{ApproveLabel: "approved"},
		Routes: []config.Route{{Match: &config.Match{}, Flow: "fix"}}}
	stored := func(id string) Ticket {
		t.Helper()
		got, err := s.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	a := mustCreate(t, s, Operator, New{Title: "a"})
	seen, err := src.Show(ctx, a.ID)
	if err != nil || seen.Revision != "1" || src.EventID(seen) != a.ID+"@1" {
		t.Fatal(seen, err)
	}

	// Approve refuses an edit since the operator looked, and writes nothing.
	if _, err := s.Edit(ctx, Operator, a.ID, ticket.Guard{}, Edit{Title: ptr("a, edited")}); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, s)
	if err := ticket.Approve(ctx, src, p, nil, seen, ticket.Decide(p, seen, true)); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatal("approved an edited ticket:", err)
	}
	if snapshot(t, s) != before {
		t.Fatal("a refused approval wrote")
	}
	// The label is guarded by the revision the operator saw.
	if err := src.AddLabel(ctx, a.ID, "approved", ticket.Guard{Revision: seen.Revision}); !errors.Is(err, ticket.ErrChanged) {
		t.Fatal("stale label guard:", err)
	}
	seen, _ = src.Show(ctx, a.ID)
	if err := ticket.Approve(ctx, src, p, nil, seen, ticket.Decide(p, seen, true)); err != nil {
		t.Fatal(err)
	}
	if got := stored(a.ID); !slices.Contains(got.Labels, "approved") || got.Revision != 3 {
		t.Fatal("approve:", got)
	}

	if err := ticket.Hold(ctx, src, "approved", a.ID); err != nil {
		t.Fatal(err)
	}
	if got := stored(a.ID); slices.Contains(got.Labels, "approved") || got.Revision != 4 {
		t.Fatal("hold:", got)
	}

	// Release guards on the status and assignee the operator saw.
	if _, err := s.AddLabel(ctx, Operator, a.ID, "approved", ticket.Guard{}); err != nil {
		t.Fatal(err)
	}
	open, _ := src.Show(ctx, a.ID)
	if _, err := s.Claim(ctx, run1, a.ID, open.Revision); err != nil {
		t.Fatal(err)
	}
	if err := ticket.Release(ctx, src, open); !errors.Is(err, ticket.ErrChanged) {
		t.Fatal("released with a stale status:", err)
	}
	claimed, _ := src.Show(ctx, a.ID)
	if err := ticket.Release(ctx, src, claimed); err != nil {
		t.Fatal(err)
	}
	if got := stored(a.ID); got.Status != StatusOpen || got.Assignee != "" {
		t.Fatal("release:", got)
	}

	// Complete closes with a note and keeps the assignee.
	if _, err := s.Claim(ctx, run2, a.ID, rev(stored(a.ID))); err != nil {
		t.Fatal(err)
	}
	claimed, _ = src.Show(ctx, a.ID)
	if _, err := s.Edit(ctx, Operator, a.ID, ticket.Guard{}, Edit{Acceptance: ptr("more")}); err != nil {
		t.Fatal(err)
	}
	if err := ticket.Complete(ctx, src, claimed, "r2"); err == nil || stored(a.ID).Status != StatusInProgress {
		t.Fatal("completed against changed requirements:", err)
	}
	claimed, _ = src.Show(ctx, a.ID)
	if err := ticket.Complete(ctx, src, claimed, "r2"); err != nil {
		t.Fatal(err)
	}
	got := stored(a.ID)
	events, _ := s.Events(ctx, a.ID)
	last := events[len(events)-1]
	if got.Status != StatusClosed || got.Assignee != "mola:r2" || last.Kind != "close" ||
		string(last.Data) != `{"note":"Operator accepted Mola run r2"}` || last.Actor != "operator" {
		t.Fatal("complete:", got, last)
	}
	if found, _ := s.Search(ctx, "accepted", AllWords, 5); len(found) != 1 {
		t.Fatal("the note isn't searchable")
	}
}

func TestSourceUpdateShapes(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	src := s.Source()
	a := mustCreate(t, s, Operator, New{Title: "a", Labels: approved})
	a, _ = s.Claim(ctx, run1, a.ID, rev(a))
	open, closed, deferred, none := StatusOpen, StatusClosed, StatusDeferred, ""
	before := snapshot(t, s)
	for name, c := range map[string]ticket.Change{
		"status only":       {Status: &open},
		"assignee only":     {Assignee: &none},
		"note only":         {Note: "hi"},
		"release with note": {Status: &open, Assignee: &none, Note: "hi"},
		"close and assign":  {Status: &closed, Assignee: &none},
		"defer":             {Status: &deferred},
		"assign":            {Status: &open, Assignee: ptr("someone")},
	} {
		if err := src.Update(ctx, a.ID, ticket.Guard{}, c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if snapshot(t, s) != before {
		t.Fatal("a refused update wrote")
	}
}

func TestSourceReads(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	src := s.Source()
	a := mustCreate(t, s, Operator, New{Title: "a", Labels: []string{"approved"}})
	b := mustCreate(t, s, Operator, New{Title: "b", Labels: approved})
	s.Claim(ctx, run1, b.ID, rev(b))

	ready, err := src.Ready(ctx)
	if err != nil || len(ready) != 1 || ready[0].ID != a.ID || src.EventID(ready[0]) != a.ID+"@1" ||
		!slices.Equal(ready[0].Labels, []string{"approved"}) {
		t.Fatal("ready:", ready, err)
	}
	listed, err := src.List(ctx, StatusInProgress, "blocked")
	if err != nil || len(listed) != 1 || src.EventID(listed[0]) != b.ID+"@2" || listed[0].Assignee != "mola:r1" {
		t.Fatal("list:", listed, err)
	}
	if none, err := src.List(ctx, "blocked"); err != nil || none != nil {
		t.Fatal("a status native lacks:", none, err)
	}
	if _, err := src.Show(ctx, "mo-none"); err == nil {
		t.Fatal("showed a missing ticket")
	}
	if err := src.Close(); err != nil {
		t.Fatal(err)
	}
}
