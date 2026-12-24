package ticketdb

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/ticket"
)

// routedByType sends bugs to fix and tasks to plan, holds epics for a
// council, and has no route for the rest.
func routedByType(_ context.Context, t ticket.Ticket) (ticket.Decision, error) {
	switch t.Type {
	case "bug":
		return ticket.Decision{State: ticket.Routed, Flow: "fix"}, nil
	case "task":
		return ticket.Decision{State: ticket.Routed, Flow: "plan"}, nil
	case "epic":
		return ticket.Decision{State: ticket.Triaging, Why: "waiting for the council"}, nil
	}
	return ticket.Decision{State: ticket.Unrouted}, nil
}

func openRouted(t *testing.T) *Store {
	t.Helper()
	o := options()
	o.Decide = routedByType
	s, err := Open(filepath.Join(t.TempDir(), "tickets.db"), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// However a ticket is approved, the event that does it says for which flow.
func TestApprovalRecordsTheFlow(t *testing.T) {
	ctx := t.Context()
	s := openRouted(t)
	created := mustCreate(t, s, Operator, New{Title: "a", Type: "bug", Labels: approved})
	labelled := mustCreate(t, s, Operator, New{Title: "b"})
	want := func(id, flow string, rev int64) {
		t.Helper()
		got, err := s.Get(ctx, id)
		if err != nil || got.ApprovedFlow != flow || got.Revision != rev || got.Common().ApprovedFlow != flow {
			t.Fatalf("approved for %q at revision %d, want %q at %d: %v", got.ApprovedFlow, got.Revision, flow, rev, err)
		}
	}
	label := func(id, l string) {
		t.Helper()
		if _, err := s.AddLabel(ctx, Operator, id, l, ticket.Guard{}); err != nil {
			t.Fatal(err)
		}
	}
	want(created.ID, "fix", 1)
	want(labelled.ID, "", 1)
	label(labelled.ID, "ui")
	want(labelled.ID, "", 2)
	label(labelled.ID, "approved")
	want(labelled.ID, "plan", 3)
	label(labelled.ID, "approved") // the same approval writes nothing
	want(labelled.ID, "plan", 3)

	// Approving again after the route changed is a new approval.
	if _, err := s.Edit(ctx, Operator, labelled.ID, ticket.Guard{}, Edit{Type: ptr("bug")}); err != nil {
		t.Fatal(err)
	}
	want(labelled.ID, "plan", 4)
	label(labelled.ID, "approved")
	want(labelled.ID, "fix", 5)
	events, err := s.Events(ctx, labelled.ID)
	if err != nil || events[4].Kind != "label" || string(events[4].Data) != `{"approved_flow":"fix","label":"approved"}` {
		t.Fatal(events, err)
	}
	// An approval without a route replaces an earlier one with it.
	if _, err := s.Edit(ctx, Operator, labelled.ID, ticket.Guard{}, Edit{Type: ptr("chore")}); err != nil {
		t.Fatal(err)
	}
	label(labelled.ID, "approved")
	want(labelled.ID, "", 7)
}

func TestExportKeepsApprovals(t *testing.T) {
	ctx := t.Context()
	s, to := openRouted(t), openTest(t)
	a := mustCreate(t, s, Operator, New{Title: "a", Type: "bug", Labels: approved})
	var out, again bytes.Buffer
	if _, err := s.Export(ctx, &out); err != nil {
		t.Fatal(err)
	}
	recs, err := ReadExport(options(), bytes.NewReader(out.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if err := to.Import(ctx, recs); err != nil {
		t.Fatal(err)
	}
	if got, err := to.Get(ctx, a.ID); err != nil || got.ApprovedFlow != "fix" {
		t.Fatal(got, err)
	}
	if _, err := to.Export(ctx, &again); err != nil || again.String() != out.String() {
		t.Fatal(again.String(), err)
	}
}

// Approvals brought from Beads are for where the project sends them on import.
func TestFromBeadsApprovesForTheRoute(t *testing.T) {
	o := options()
	o.Decide = routedByType
	line := `{"_type":"issue","id":"a1","title":"x","status":"open","issue_type":"bug","labels":["approved"],"created_at":"2026-12-19T02:00:00Z"}`
	recs, _, err := FromBeads(t.Context(), o, []byte(line), "")
	if err != nil || recs[0].ApprovedFlow != "fix" {
		t.Fatal(recs, err)
	}
	s := openRouted(t)
	if err := s.Import(t.Context(), recs); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(t.Context(), "a1"); err != nil || got.ApprovedFlow != "fix" {
		t.Fatal(got, err)
	}
}

// A run that picks its own ticket can't take one whose approval was for
// another flow, and a council run can't take the ticket it is judging.
func TestClaimNeedsApprovalForTheRoute(t *testing.T) {
	ctx := t.Context()
	s := openRouted(t)
	for typ, want := range map[string]string{
		"task": "isn't approved to run plan", "chore": "approved to run fix, but no route", "epic": "has no route yet", "bug": "",
	} {
		a := mustCreate(t, s, Operator, New{Title: "a", Type: "bug", Labels: approved})
		if typ != "bug" {
			var err error
			if a, err = s.Edit(ctx, Operator, a.ID, ticket.Guard{}, Edit{Type: &typ}); err != nil {
				t.Fatal(err)
			}
		}
		_, err := s.Claim(ctx, Actor{Run: "for-" + typ}, a.ID, rev(a))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", typ, err, want)
		}
	}
	// Approved before the council saw it.
	a := mustCreate(t, s, Operator, New{Title: "a", Type: "epic", Labels: approved})
	if _, err := s.Claim(ctx, run1, a.ID, rev(a)); err == nil || !strings.Contains(err.Error(), "has no route yet") {
		t.Fatal(err)
	}
	// Without any routes, approval is all there is.
	plain := openTest(t)
	b := mustCreate(t, plain, Operator, New{Title: "b", Labels: approved})
	if _, err := plain.Claim(ctx, run1, b.ID, rev(b)); err != nil {
		t.Fatal(err)
	}
}

// A project whose tickets were approved before Mola recorded the flow, or
// that changes its routes, asks again rather than running them elsewhere.
func TestDecideHoldsApprovalForAnotherFlow(t *testing.T) {
	ctx := t.Context()
	s := openRouted(t)
	a := mustCreate(t, s, Operator, New{Title: "a", Type: "bug", Labels: approved})
	src := s.Source()
	p := func(flow string) *config.Project {
		return &config.Project{Tickets: config.Tickets{ApproveLabel: "approved"},
			Routes: []config.Route{{Match: &config.Match{}, Flow: flow}}}
	}
	state := func(flow string) ticket.Decision {
		t.Helper()
		tk, err := src.Show(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		return ticket.Decide(p(flow), tk, true)
	}
	if d := state("fix"); d.State != ticket.Routed {
		t.Fatal(d)
	}
	if d := state("plan"); d.State != ticket.Unapproved || !strings.Contains(d.Why, "now goes to plan") {
		t.Fatal(d)
	}
	tk, _ := src.Show(ctx, a.ID)
	if err := ticket.Approve(ctx, src, p("plan"), nil, tk, ticket.Decision{Flow: "plan"}); err != nil {
		t.Fatal(err)
	}
	if d := state("plan"); d.State != ticket.Routed {
		t.Fatal(d)
	}
	if _, err := s.db.Exec(`UPDATE ticket_events SET data = '{"label":"approved"}'`); err != nil {
		t.Fatal(err)
	}
	if d := state("plan"); d.State != ticket.Unapproved || !strings.Contains(d.Why, "approve it again to run plan") {
		t.Fatal(d)
	}
}
