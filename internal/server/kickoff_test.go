package server

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
	"github.com/mlloyd5/mola/internal/trigger"
)

func (b *board) file(s *ticketdb.Store, n ticketdb.New) ticketdb.Ticket {
	b.t.Helper()
	t, err := s.Create(b.t.Context(), op, n)
	b.check(err)
	return t
}

func (b *board) runTickets(flow string, ids ...string) []*store.Run {
	b.t.Helper()
	runs, err := b.srv.PollTickets(b.t.Context(), b.srv.Engine.Project.Flows[flow], b.poll[flow].(*trigger.Tickets), ids)
	b.check(err)
	return runs
}

func issue(t *testing.T, r *store.Run) (data map[string]any) {
	t.Helper()
	if err := json.Unmarshal([]byte(r.Event), &data); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestPollTicketsRunsOnlyThose(t *testing.T) {
	b, s := newNative(t)
	approved := []string{"approved"}
	queued := b.file(s, ticketdb.New{Title: "queued", Type: "bug", Labels: approved})
	if b.queue("fix") != 1 {
		t.Fatal("not queued")
	}
	other := b.file(s, ticketdb.New{Title: "approved", Type: "bug", Labels: approved})
	one := b.file(s, ticketdb.New{Title: "one", Type: "bug", Labels: approved})
	two := b.file(s, ticketdb.New{Title: "two", Type: "bug", Labels: approved})
	if runs := b.runTickets("fix"); runs != nil {
		t.Error("no tickets ran some:", runs)
	}
	runs := b.runTickets("fix", two.ID, one.ID, "t-none")
	if len(runs) != 2 || issue(t, runs[0])["issue"] != one.ID || issue(t, runs[1])["issue"] != two.ID {
		t.Fatalf("%+v", runs)
	}
	// Neither ran, and the one that wasn't queued still isn't.
	if d, err := b.srv.Engine.Store.Delivery(t.Context(), "fix", b.src.EventID(queued.Common())); err != nil || d == nil || d.State != "queued" {
		t.Error(d, err)
	}
	if d, err := b.srv.Engine.Store.Delivery(t.Context(), "fix", b.src.EventID(other.Common())); err != nil || d != nil {
		t.Error(d, err)
	}
	if b.run("fix") != 2 {
		t.Error("a later poll didn't run the rest")
	}
}

func TestPollTicketsWaitsBehindTheFlowsRun(t *testing.T) {
	b, s := newNative(t)
	ctx, st := t.Context(), b.srv.Engine.Store
	b.check(st.Enqueue(ctx, "fix", "", "", []event.Event{{ID: "busy@1", Data: map[string]any{"issue": "busy"}}}))
	c, err := st.Claim(ctx, "fix")
	b.check(err)
	tk := b.file(s, ticketdb.New{Title: "x", Type: "bug", Labels: []string{"approved"}})
	if runs := b.runTickets("fix", tk.ID); len(runs) != 0 {
		t.Fatal("two runs of one flow")
	}
	if d, err := st.Working(ctx, "fix"); err != nil || d == nil || d.EventID != "busy@1" {
		t.Error(d, err)
	}
	if d, err := st.Delivery(ctx, "fix", b.src.EventID(tk.Common())); err != nil || d == nil || d.State != "queued" {
		t.Error("it isn't in the queue:", d, err)
	}
	b.check(st.Release(ctx, c, true))
	if d, err := st.Working(ctx, "fix"); err != nil || d != nil {
		t.Error(d, err)
	}
	if runs := b.runTickets("fix", tk.ID); len(runs) != 1 {
		t.Error("it never ran")
	}
}

func TestEventCarriesThePlanAndThePreviousRun(t *testing.T) {
	b, s := newNative(t)
	ctx := t.Context()
	epic := b.file(s, ticketdb.New{Title: "plan", Type: "epic", Labels: []string{"approved", "plan:csv"}})
	tk := b.file(s, ticketdb.New{Title: "x", Type: "bug", Labels: []string{"approved", "plan:csv", "check:unit"},
		Links: []ticketdb.Link{{Kind: ticketdb.Parent, Other: epic.ID}}})
	// A delivery that an older Mola queued has none of the new fields.
	b.check(b.srv.Engine.Store.Enqueue(ctx, "fix", "", "", []event.Event{{ID: b.src.EventID(tk.Common()), Data: map[string]any{"issue": tk.ID, "title": "x"}}}))
	runs := b.runTickets("fix", tk.ID, epic.ID)
	if len(runs) != 1 {
		t.Fatalf("%d runs", len(runs))
	}
	got := issue(t, runs[0])
	for k, want := range map[string]string{"plan": "csv", "check": "unit", "stage": "", "epic": epic.ID, "previous_run": ""} {
		if got[k] != want {
			t.Errorf("%s = %v, want %q", k, got[k], want)
		}
	}
	_, err := s.AddLabel(ctx, op, tk.ID, config.StageLabel+"review", ticket.Guard{})
	b.check(err)
	again := b.runTickets("fix", tk.ID)
	if len(again) != 1 {
		t.Fatal(again)
	}
	if got := issue(t, again[0]); got["previous_run"] != runs[0].ID || got["stage"] != "review" {
		t.Errorf("%v, want the run %s", got, runs[0].ID)
	}
}

func TestPreviousRun(t *testing.T) {
	b, _ := newNative(t)
	ctx, st := t.Context(), b.srv.Engine.Store
	for _, r := range []store.Run{
		{ID: "r1", Flow: "fix", Event: `{"issue":"t-1"}`, Status: "failed"},
		{ID: "r2", Flow: "council", Event: `{"issue":"t-1"}`, Status: "succeeded"},
		{ID: "r3", Flow: "fix", Event: `{"issue":"t-2"}`, Status: "succeeded"},
		{ID: "r4", Flow: "fix", Event: `{"issue":"t-1"}`, Status: "running"},
		{ID: "r5", Flow: "fix", Event: `"t-1"`, Status: "succeeded"},
		{ID: "r6", Flow: "measure", Event: `{"issue":"t-1"}`, Status: "succeeded", StartedAt: time.Now(), Profile: store.Profile{Holdout: true}},
	} {
		b.check(st.CreateRun(ctx, &r))
	}
	if got, err := st.PreviousRun(ctx, "t-1", "council"); err != nil || got != "r1" {
		t.Error(got, err)
	}
	if got, err := st.PreviousRun(ctx, "t-3", ""); err != nil || got != "" {
		t.Error(got, err)
	}
}
