package server

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
	"github.com/mlloyd5/mola/internal/trigger"
)

// The cases of ticket_test.go against the native store, plus what is new
// natively: every change, labels included, is a new event.

func newNative(t *testing.T) (*board, *ticketdb.Store) {
	t.Helper()
	b := &board{t: t, dir: t.TempDir(), poll: map[string]trigger.Poller{}}
	flow := "trigger: {type: ticket}\nlimits: {objective_fields: [issue], max_objective_runs: 2}\nsteps:\n  s: {shell: 'true'}\n"
	for name, body := range map[string]string{
		"mola.yaml":      "tickets: {source: native}\nroutes:\n  - {match: {type: bug}, flow: fix}\n  - {match: {type: task}, flow: plan}\n",
		"flows/fix.yaml": flow, "flows/plan.yaml": flow,
	} {
		path := filepath.Join(b.dir, name)
		b.check(os.MkdirAll(filepath.Dir(path), 0o700))
		b.check(os.WriteFile(path, []byte(body), 0o600))
	}
	p, err := config.Load(b.dir)
	b.check(err)
	st, err := store.Open(filepath.Join(b.dir, "db"))
	b.check(err)
	t.Cleanup(func() { st.Close() })
	b.srv = &Server{Engine: &engine.Engine{Project: p, Store: st, Log: slog.Default()}, Log: slog.Default()}
	// Opened before there are tickets, as serve is.
	src, err := ticketdb.SourceFor(p)
	b.check(err)
	t.Cleanup(func() { src.Close() })
	for name, fl := range p.Flows {
		b.poll[name], err = trigger.For(p, fl, src)
		b.check(err)
	}
	if b.run("fix") != 0 {
		t.Fatal("ran with no tickets")
	}
	if _, err := os.Stat(ticketdb.Path(p)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("polling created tickets.db:", err)
	}
	s, err := ticketdb.Open(ticketdb.Path(p), ticketdb.OptionsFor(p))
	b.check(err)
	t.Cleanup(func() { s.Close() })
	return b, s
}

func (b *board) runs(flow string) []store.Run {
	b.t.Helper()
	runs, err := b.srv.Engine.Store.ListRuns(b.t.Context(), flow, 10)
	b.check(err)
	return runs
}

func (b *board) inboxEmpty() {
	b.t.Helper()
	if items, err := b.srv.Engine.Store.Inbox(b.t.Context()); err != nil || len(items) != 0 {
		b.t.Fatal(items, err)
	}
}

var op = ticketdb.Operator

func TestNativeTicketsReachOneFlowOnce(t *testing.T) {
	ctx := t.Context()
	b, s := newNative(t)
	a, err := s.Create(ctx, op, ticketdb.New{Title: "T", Type: "bug"})
	b.check(err)
	if b.run("fix")+b.run("plan") != 0 {
		t.Fatal("ran without approval")
	}
	_, err = s.AddLabel(ctx, op, a.ID, "approved", ticket.Guard{})
	b.check(err)
	if b.run("plan") != 0 || b.run("fix") != 1 || b.run("fix") != 0 {
		t.Fatal("want exactly one run, in fix")
	}
	// An unclaimed ticket that keeps changing is bounded by the objective.
	for _, title := range []string{"T2", "T3", "T4"} {
		_, err := s.Edit(ctx, op, a.ID, ticket.Guard{}, ticketdb.Edit{Title: &title})
		b.check(err)
		b.run("fix")
	}
	ok := 0
	for _, r := range b.runs("fix") {
		if r.Status == store.StatusSucceeded {
			ok++
		}
	}
	if ok != 2 {
		t.Fatalf("want 2 successful runs per ticket, got %d", ok)
	}
}

func TestNativeQueuedTicketIsRecheckedBeforeRunning(t *testing.T) {
	for name, change := range map[string]func(*ticketdb.Store, string) error{
		"approval withdrawn": func(s *ticketdb.Store, id string) error {
			_, err := s.RemoveLabel(t.Context(), op, id, "approved", ticket.Guard{})
			return err
		},
		"moved to another flow": func(s *ticketdb.Store, id string) error {
			task := "task"
			_, err := s.Edit(t.Context(), op, id, ticket.Guard{}, ticketdb.Edit{Type: &task})
			return err
		},
		"claimed": func(s *ticketdb.Store, id string) error {
			got, err := s.Get(t.Context(), id)
			if err == nil {
				_, err = s.Claim(t.Context(), ticketdb.Actor{Run: "elsewhere"}, id, strconv.FormatInt(got.Revision, 10))
			}
			return err
		},
		"closed": func(s *ticketdb.Store, id string) error {
			_, err := s.CloseTicket(t.Context(), op, id, ticket.Guard{}, false, "")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			b, s := newNative(t)
			a, err := s.Create(ctx, op, ticketdb.New{Title: "T", Type: "bug", Labels: []string{"approved"}})
			b.check(err)
			if b.queue("fix") != 1 {
				t.Fatal("not queued")
			}
			b.check(change(s, a.ID))
			if b.run("fix") != 0 {
				t.Fatal("ran a ticket that is no longer wanted")
			}
			b.inboxEmpty()
		})
	}
}

// Readiness changes at the same revision when a blocker reopens and closes
// again, so the same event is dropped while queued and offered again later.
func TestNativeBlockerReopenedAndClosed(t *testing.T) {
	ctx := t.Context()
	b, s := newNative(t)
	a, err := s.Create(ctx, op, ticketdb.New{Title: "T", Type: "bug", Labels: []string{"approved"}})
	b.check(err)
	blocker, err := s.Create(ctx, op, ticketdb.New{Title: "blocker", Type: "chore", Blocks: []string{a.ID}})
	b.check(err)
	_, err = s.CloseTicket(ctx, op, blocker.ID, ticket.Guard{}, false, "")
	b.check(err)
	if b.queue("fix") != 1 {
		t.Fatal("not queued")
	}
	_, err = s.Reopen(ctx, op, blocker.ID, ticket.Guard{})
	b.check(err)
	if b.run("fix") != 0 {
		t.Fatal("ran a blocked ticket")
	}
	b.inboxEmpty()
	_, err = s.CloseTicket(ctx, op, blocker.ID, ticket.Guard{}, false, "")
	b.check(err)
	if b.run("fix") != 1 {
		t.Fatal("did not run once unblocked again")
	}
	if got := b.runs("fix")[0].EventID; got != a.ID+"@2" {
		t.Fatal("ran another revision:", got)
	}
}

func TestNativeEditedTicketRunsWithNewContent(t *testing.T) {
	ctx := t.Context()
	b, s := newNative(t)
	a, err := s.Create(ctx, op, ticketdb.New{Title: "T", Type: "bug", Labels: []string{"approved"}})
	b.check(err)
	b.queue("fix")
	d := "more detail"
	_, err = s.Edit(ctx, op, a.ID, ticket.Guard{}, ticketdb.Edit{Description: &d})
	b.check(err)
	if n := b.run("fix"); n != 1 {
		t.Fatal("want only the edited revision to run, got", n)
	}
	if ev := b.runs("fix")[0].Event; !strings.Contains(ev, `"revision":"2"`) || !strings.Contains(ev, d) {
		t.Fatal(ev)
	}
}

// Natively a label change is a new revision, so the queued copy is dropped
// as edited and the new one runs with the current labels.
func TestNativeLabelChangeRequeues(t *testing.T) {
	ctx := t.Context()
	b, s := newNative(t)
	a, err := s.Create(ctx, op, ticketdb.New{Title: "T", Type: "bug", Labels: []string{"approved"}})
	b.check(err)
	b.queue("fix")
	_, err = s.AddLabel(ctx, op, a.ID, "security", ticket.Guard{})
	b.check(err)
	if b.run("fix") != 1 {
		t.Fatal("did not run")
	}
	runs := b.runs("fix")
	if len(runs) != 1 || runs[0].EventID != a.ID+"@2" || !strings.Contains(runs[0].Event, `"labels":["approved","security"]`) {
		t.Fatal(runs)
	}
	if d, err := b.srv.Engine.Store.Delivery(ctx, "fix", a.ID+"@1"); err != nil || d != nil {
		t.Fatal("the old revision is still in the inbox:", d, err)
	}
}

// Holding then approving a ticket that already ran unclaimed is new work,
// as agreed: it runs once more, within the flow's run limit.
func TestNativeReapprovalIsNewWork(t *testing.T) {
	ctx := t.Context()
	b, s := newNative(t)
	a, err := s.Create(ctx, op, ticketdb.New{Title: "T", Type: "bug", Labels: []string{"approved"}})
	b.check(err)
	if b.run("fix") != 1 || b.run("fix") != 0 {
		t.Fatal("want one run")
	}
	cycle := func() {
		t.Helper()
		_, err := s.RemoveLabel(ctx, op, a.ID, "approved", ticket.Guard{})
		b.check(err)
		_, err = s.AddLabel(ctx, op, a.ID, "approved", ticket.Guard{})
		b.check(err)
	}
	cycle()
	if b.run("fix") != 1 {
		t.Fatal("re-approval was not new work")
	}
	cycle()
	b.run("fix")
	ok := 0
	for _, r := range b.runs("fix") {
		if r.Status == store.StatusSucceeded {
			ok++
		}
	}
	if ok != 2 {
		t.Fatal("the run limit did not hold:", ok)
	}
}
