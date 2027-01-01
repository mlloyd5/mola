package ticketdb

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/ticket"
)

// owned is a project with settings, its store, and the runs that Filer knows.
type owned struct {
	*Store
	t    *testing.T
	p    *config.Project
	path string
	runs map[string]string // run to its ticket
}

const bugs = "project_usd_per_day: 5\nautonomy: {approve: {type: bug}, close: accepted}\n"

func newOwned(t *testing.T, settings, project string) *owned {
	t.Helper()
	o := &owned{t: t, path: filepath.Join(t.TempDir(), "settings.yaml"), runs: map[string]string{}}
	t.Setenv("MOLA_SETTINGS", o.path)
	o.settings(settings)
	dir := t.TempDir()
	const flow = "trigger: {type: ticket}\nlimits: {objective_fields: [issue], max_objective_runs: 2}\nsteps: {s: {shell: 'true'}}\n"
	for name, text := range map[string]string{
		"mola.yaml":        project + "routes:\n  - {match: {type: bug, labels: [other]}, flow: other}\n  - {match: {type: bug, labels: [costly]}, flow: costly}\n  - {match: {type: [bug, chore]}, flow: fix}\n",
		"flows/fix.yaml":   flow,
		"flows/other.yaml": flow,
		// It counts money, not runs.
		"flows/costly.yaml": strings.Replace(flow, "max_objective_runs: 2", "max_objective_cost_usd: 2, reserve_usd: 1", 1),
	} {
		path := filepath.Join(dir, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	if o.p, err = config.Load(dir); err != nil {
		t.Fatal(err)
	}
	if o.Store, err = Open(Path(o.p), OptionsFor(o.p)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { o.Close() })
	return o
}

func (o *owned) settings(text string) {
	o.t.Helper()
	if err := os.WriteFile(o.path, []byte(text), 0o600); err != nil {
		o.t.Fatal(err)
	}
}

// settle makes every ticket look as if nobody had touched it for a while.
func (o *owned) settle() {
	o.t.Helper()
	if _, err := o.db.Exec(`UPDATE tickets SET updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-3 minutes')`); err != nil {
		o.t.Fatal(err)
	}
}

func (o *owned) approvable(flow string) (ids []string) {
	o.t.Helper()
	list, err := o.Approvable(o.t.Context(), o.p, flow, func(_ context.Context, run string) (string, bool, error) {
		id, ok := o.runs[run]
		return id, ok, nil
	})
	if err != nil {
		o.t.Fatal(err)
	}
	for _, a := range list {
		ids = append(ids, a.Ticket.ID)
	}
	return ids
}

func (o *owned) want(ids ...string) {
	o.t.Helper()
	if got := o.approvable(""); !slices.Equal(got, ids) {
		o.t.Fatalf("approves %v, want %v", got, ids)
	}
}

func (o *owned) must(_ Ticket, err error) {
	o.t.Helper()
	if err != nil {
		o.t.Fatal(err)
	}
}

func TestSettingsApprove(t *testing.T) {
	ctx, none := t.Context(), ticket.Guard{}
	o := newOwned(t, bugs, "")
	bug := mustCreate(t, o.Store, Operator, New{Title: "a", Type: "bug"})
	other := mustCreate(t, o.Store, Operator, New{Title: "b", Type: "bug", Labels: []string{"other"}})
	mustCreate(t, o.Store, Operator, New{Title: "another type", Type: "chore"})
	mustCreate(t, o.Store, Operator, New{Title: "no limit on its runs", Type: "bug", Labels: []string{"costly"}})
	mustCreate(t, o.Store, Operator, New{Title: "waits", Type: "bug", Links: []Link{{WaitsFor, bug.ID}}})
	mustCreate(t, o.Store, Operator, New{Title: "approved", Type: "bug", Labels: approved})
	o.want() // someone may still be writing them
	o.settle()
	o.want(bug.ID, other.ID)
	if got := o.approvable("fix"); !slices.Equal(got, []string{bug.ID}) {
		t.Fatal(got)
	}
	// An edit starts the wait again.
	o.must(o.Edit(ctx, Operator, bug.ID, none, Edit{Title: ptr("better")}))
	o.want(other.ID)
	o.settle()

	list, err := o.Approvable(ctx, o.p, "fix", nil)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := o.ApproveAll(ctx, append(list, Approval{other, "other"})) // other as it was filed
	if err != nil || len(ids) != 2 {
		t.Fatal(ids, err)
	}
	got, err := o.Get(ctx, bug.ID)
	if err != nil || got.ApprovedFlow != "fix" || got.ApprovedBy != "settings" || !slices.Contains(got.Labels, "approved") {
		t.Fatalf("%+v %v", got, err)
	}
	events, err := o.Events(ctx, bug.ID)
	if e := events[len(events)-1]; err != nil || e.Kind != "label" || e.Actor != "settings" {
		t.Fatal(events, err)
	}
	o.settle()
	o.want()

	for _, off := range []string{"", "project_usd_per_day: 5\n", "project_usd_per_day: 5\nautonomy: {close: accepted}\n", "autonomy: {approve: {type: bug}}\n", "oops: 1\n"} {
		o := newOwned(t, off, "")
		mustCreate(t, o.Store, Operator, New{Title: "a", Type: "bug"})
		o.settle()
		o.want()
	}
}

func TestSettingsLoseARace(t *testing.T) {
	ctx := t.Context()
	o := newOwned(t, bugs, "")
	a, b := mustCreate(t, o.Store, Operator, New{Title: "a", Type: "bug"}), mustCreate(t, o.Store, Operator, New{Title: "b", Type: "bug"})
	o.settle()
	list, err := o.Approvable(ctx, o.p, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	o.must(o.Edit(ctx, Operator, a.ID, ticket.Guard{}, Edit{Title: ptr("changed")}))
	if ids, err := o.ApproveAll(ctx, list); err != nil || !slices.Equal(ids, []string{b.ID}) {
		t.Fatal(ids, err)
	}
	if got, err := o.Get(ctx, a.ID); err != nil || len(got.Labels) != 0 {
		t.Fatal(got, err)
	}
}

// What the operator decided about a ticket stands.
func TestSettingsRespectTheOperator(t *testing.T) {
	ctx, none := t.Context(), ticket.Guard{}
	o := newOwned(t, bugs, "tickets: {stages: [build, test]}\n")
	id := mustCreate(t, o.Store, Operator, New{Title: "a", Type: "bug", Labels: []string{"stage:build"}}).ID
	take := func() {
		o.must(o.RemoveLabel(ctx, Operator, id, "approved", none))
		o.settle()
	}
	o.must(o.Approve(ctx, Settings, id, "fix", none))
	take()
	o.want()
	// Another change doesn't say yes.
	o.must(o.Note(ctx, Operator, id, "not now"))
	o.must(o.AddLabel(ctx, Operator, id, "ui", none))
	o.settle()
	o.want()
	// Approving it does, and an advance after that takes the approval for the
	// old stage only.
	o.must(o.Approve(ctx, Operator, id, "fix", none))
	tk, err := o.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	o.must(o.Claim(ctx, run1, id, rev(tk)))
	o.must(o.Advance(ctx, Operator, id, none, "build", "test", ""))
	o.settle()
	o.want(id)
	// So does a plan that rewrites the ticket.
	o.must(o.Approve(ctx, Operator, id, "fix", none))
	if err := o.Batch(ctx, Operator, map[string]any{"plan": "p"}, func(b *Batch) error {
		b.RemoveLabel(ctx, id, "approved")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	o.settle()
	o.want(id)
	// Before that, the operator had said no.
	o.must(o.Approve(ctx, Operator, id, "fix", none))
	take()
	o.want()
}

func TestSettingsAndTicketsFiledByRuns(t *testing.T) {
	const alsoRuns = "project_usd_per_day: 5\nautonomy: {approve: {type: bug, filed_by_runs: true}}\n"
	ctx := t.Context()
	o := newOwned(t, bugs, "")
	mine := mustCreate(t, o.Store, Operator, New{Title: "mine", Type: "bug", Labels: approved})
	o.must(o.Claim(ctx, run1, mine.ID, rev(mine)))
	first := mustCreate(t, o.Store, run1, New{Title: "found on mine", Type: "bug"})
	mustCreate(t, o.Store, run2, New{Title: "found on that", Type: "bug", Links: []Link{{DiscoveredFrom, first.ID}}})
	// This one hides where it comes from: its run worked on first.
	mustCreate(t, o.Store, Actor{Run: "r3"}, New{Title: "found on that too", Type: "bug", Links: []Link{{DiscoveredFrom, mine.ID}}})
	alone := mustCreate(t, o.Store, Actor{Run: "r4"}, New{Title: "from a nightly check", Type: "bug"})
	mustCreate(t, o.Store, Actor{Run: "gone"}, New{Title: "nobody knows this run", Type: "bug"})
	o.runs = map[string]string{"r1": mine.ID, "r2": first.ID, "r3": first.ID, "r4": ""}
	o.settle()
	o.want()

	o = &owned{Store: o.Store, t: t, p: reload(t, o, alsoRuns), path: o.path, runs: o.runs}
	o.want(first.ID, alone.ID)

	// Someone else's ticket from Beads is no ticket of the operator's.
	if _, err := o.db.Exec(`UPDATE tickets SET created_by = 'bob' WHERE id = ?`, mine.ID); err != nil {
		t.Fatal(err)
	}
	o.want(alone.ID)
}

func reload(t *testing.T, o *owned, settings string) *config.Project {
	t.Helper()
	o.settings(settings)
	p, err := config.Load(o.p.Dir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// An approval by the settings lasts only as long as they say so. One by the
// operator has nothing to do with them.
func TestApprovalIsWithdrawn(t *testing.T) {
	ctx, none := t.Context(), ticket.Guard{}
	o := newOwned(t, bugs, "")
	a := mustCreate(t, o.Store, Operator, New{Title: "a", Type: "bug"}).ID
	b := mustCreate(t, o.Store, Operator, New{Title: "b", Type: "bug"}).ID
	o.must(o.Approve(ctx, Settings, a, "fix", none))
	o.must(o.Approve(ctx, Operator, b, "fix", none))
	state := func(id string) ticket.Decision {
		t.Helper()
		tk, err := o.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return ticket.Decide(o.p, tk.Common(), true)
	}
	claim := func(id string, by Actor) error {
		tk, err := o.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		_, err = o.Claim(ctx, by, id, rev(tk))
		return err
	}
	if state(a).State != ticket.Routed || state(b).State != ticket.Routed {
		t.Fatal(state(a), state(b))
	}
	o.settings("project_usd_per_day: 5\n")
	if d := state(a); d.State != ticket.Unapproved || !strings.Contains(d.Why, "your settings no longer approve it") {
		t.Fatal(d)
	}
	if err := claim(a, run1); err == nil || !strings.Contains(err.Error(), "your settings no longer approve it") {
		t.Fatal(err)
	}
	if err := claim(b, run2); err != nil {
		t.Fatal(err)
	}
	// They can also take back only what they said about tickets of runs.
	const alsoRuns = "project_usd_per_day: 5\nautonomy: {approve: {type: bug, filed_by_runs: true}}\n"
	o.p = reload(t, o, alsoRuns)
	c := mustCreate(t, o.Store, run1, New{Title: "c", Type: "bug"}).ID
	o.must(o.Approve(ctx, Settings, c, "fix", none))
	if state(a).State != ticket.Routed || state(c).State != ticket.Routed {
		t.Fatal(state(a), state(c))
	}
	o.settings(strings.Replace(alsoRuns, "true", "false", 1))
	if state(a).State != ticket.Routed || state(c).State != ticket.Unapproved {
		t.Fatal(state(a), state(c))
	}
	if err := claim(c, Actor{Run: "r9"}); err == nil || !strings.Contains(err.Error(), "your settings no longer approve it") {
		t.Fatal(err)
	}
	// The operator's word replaces that of the settings, once.
	o.must(o.Approve(ctx, Operator, a, "fix", none))
	tk, err := o.Get(ctx, a)
	if err != nil || tk.ApprovedBy != "operator" || state(a).State != ticket.Routed {
		t.Fatal(tk, state(a), err)
	}
	o.must(o.Approve(ctx, Operator, a, "fix", none))
	o.must(o.Approve(ctx, Settings, a, "fix", none))
	if now, err := o.Get(ctx, a); err != nil || now.Revision != tk.Revision || now.ApprovedBy != "operator" {
		t.Fatal(now, err)
	}
}

func TestWhatSettingsMayDo(t *testing.T) {
	ctx, none := t.Context(), ticket.Guard{}
	o := newOwned(t, bugs, "")
	id := mustCreate(t, o.Store, Operator, New{Title: "a", Type: "bug"}).ID
	before := snapshot(t, o.Store)
	for what, err := range map[string]error{
		"edit":    second(o.Edit(ctx, Settings, id, none, Edit{Title: ptr("x")})),
		"label":   second(o.AddLabel(ctx, Settings, id, "stage:build", none)),
		"unlabel": second(o.RemoveLabel(ctx, Settings, id, "approved", none)),
		"defer":   second(o.Defer(ctx, Settings, id, none, "")),
		"reopen":  second(o.Reopen(ctx, Settings, id, none)),
		"claim":   second(o.Claim(ctx, Settings, id, "1")),
		"batch":   o.Batch(ctx, Settings, nil, func(b *Batch) error { return nil }),
	} {
		if err == nil {
			t.Errorf("settings may %s", what)
		}
	}
	if snapshot(t, o.Store) != before {
		t.Error("a refused write wrote something")
	}
	o.must(o.CloseTicket(ctx, Settings, id, none, false, ""))
	to := importInto(t, export(t, o.Store))
	if events, err := to.Events(ctx, id); err != nil || events[1].Actor != "settings" {
		t.Error(events, err)
	}
}

// held is a ticket that run r1 has claimed, with the labels.
func (o *owned) held(labels ...string) Ticket {
	o.t.Helper()
	tk := mustCreate(o.t, o.Store, Operator, New{Title: "a", Type: "bug", Labels: append(labels, "approved")})
	tk, err := o.Claim(o.t.Context(), run1, tk.ID, rev(tk))
	if err != nil {
		o.t.Fatal(err)
	}
	return tk
}

func (o *owned) work(reviewed bool) Accepted {
	return Accepted{Run: "r1", Commit: "0123456789abcdef", Reviewed: reviewed, Allowed: func() error { return nil },
		Next: func(t ticket.Ticket) (string, string, error) {
			from, to, _, err := ticket.NextStage(o.p, t, "fix")
			return from, to, err
		}}
}

func TestAcceptCloses(t *testing.T) {
	ctx := t.Context()
	o := newOwned(t, bugs, "")
	tk := o.held()
	// The run's own notes and what it files change nothing about the task.
	o.must(o.Note(ctx, run1, tk.ID, "done"))
	mustCreate(t, o.Store, run1, New{Title: "found", Type: "bug"})
	for range 2 { // the second time, after a crash, there is nothing left to do
		if stage, err := o.Accept(ctx, tk.ID, o.work(true)); err != nil || stage != "" {
			t.Fatal(stage, err)
		}
	}
	got, err := o.Get(ctx, tk.ID)
	events, eerr := o.Events(ctx, tk.ID)
	last := events[len(events)-1]
	if err != nil || eerr != nil || got.Status != StatusClosed || last.Kind != "close" || last.Actor != "settings" || events[len(events)-2].Kind != "note" {
		t.Fatal(got, events, err, eerr)
	}
	for _, part := range []string{"run r1", "commit 0123456789ab"} {
		if !strings.Contains(string(last.Data), part) {
			t.Error(string(last.Data))
		}
	}
	// Reopened and accepted by hand since: that run's work isn't new.
	o.must(o.Reopen(ctx, Operator, tk.ID, ticket.Guard{}))
	if _, err := o.Accept(ctx, tk.ID, o.work(true)); err != nil {
		t.Fatal(err)
	}
	if got, _ := o.Get(ctx, tk.ID); got.Status != StatusOpen {
		t.Fatal("closed a second time for the same work")
	}
}

func TestAcceptAdvances(t *testing.T) {
	ctx := t.Context()
	for _, reviewed := range []bool{true, false} {
		o := newOwned(t, bugs, "tickets: {stages: [build, test]}\n")
		tk := o.held("stage:build")
		if stage, err := o.Accept(ctx, tk.ID, o.work(reviewed)); err != nil || stage != "test" {
			t.Fatal(stage, err)
		}
		got, err := o.Get(ctx, tk.ID)
		if err != nil || got.Status != StatusOpen || got.Assignee != "" || !slices.Equal(got.Labels, []string{"stage:test"}) {
			t.Fatal(got, err)
		}
		if events, err := o.Events(ctx, tk.ID); err != nil || events[2].Actor != "settings" || events[2].Kind != "release" {
			t.Fatal(events, err)
		}
		// The last stage closes, but not without a review.
		tk, err = o.Approve(ctx, Operator, tk.ID, "fix", ticket.Guard{})
		o.must(tk, err)
		o.must(o.Claim(ctx, run2, tk.ID, rev(tk)))
		a := o.work(reviewed)
		a.Run = "r2"
		_, err = o.Accept(ctx, tk.ID, a)
		got, _ = o.Get(ctx, tk.ID)
		if reviewed && (err != nil || got.Status != StatusClosed) {
			t.Fatal(got, err)
		}
		if left := new(LeftError); !reviewed && (!errors.As(err, &left) || !strings.Contains(left.Why, "nobody reviewed") || got.Status != StatusInProgress) {
			t.Fatal(got, err)
		}
	}
}

func TestAcceptLeavesTheTicket(t *testing.T) {
	ctx, none := t.Context(), ticket.Guard{}
	for name, c := range map[string]struct {
		do   func(o *owned, id string) error
		want string
	}{
		"edited":        {func(o *owned, id string) error { return second(o.Edit(ctx, Operator, id, none, Edit{Title: ptr("x")})) }, "it changed after run r1 claimed it (edit by operator)"},
		"labelled":      {func(o *owned, id string) error { return second(o.AddLabel(ctx, Operator, id, "ui", none)) }, "(label by operator)"},
		"approval gone": {func(o *owned, id string) error { return second(o.RemoveLabel(ctx, Operator, id, "approved", none)) }, "(unlabel by operator)"},
		"linked": {func(o *owned, id string) error {
			b := mustCreate(t, o.Store, Operator, New{Title: "b"})
			return second(o.Link(ctx, Operator, id, WaitsFor, b.ID, none))
		}, "(link by operator)"},
		"released": {func(o *owned, id string) error { return second(o.Release(ctx, Operator, id, none)) }, "no longer holds it: it is open"},
		"closed":   {func(o *owned, id string) error { return second(o.CloseTicket(ctx, Operator, id, none, false, "")) }, "no longer holds it: it is closed"},
		"taken by another run": {func(o *owned, id string) error {
			tk, err := o.Release(ctx, Operator, id, none)
			return errors.Join(err, second(o.Claim(ctx, run2, id, rev(tk))))
		}, "no longer holds it"},
		"open children": {func(o *owned, id string) error {
			mustCreate(t, o.Store, Operator, New{Title: "child", Links: []Link{{Parent, id}}})
			return nil
		}, "open"},
		"gone": {func(o *owned, id string) error {
			_, err := o.db.Exec(`DELETE FROM tickets WHERE id = ?`, id)
			return err
		}, "no ticket"},
	} {
		t.Run(name, func(t *testing.T) {
			o := newOwned(t, bugs, "")
			id := o.held().ID
			if name == "gone" {
				if _, err := o.db.Exec(`PRAGMA foreign_keys = 0`); err != nil {
					t.Fatal(err)
				}
			}
			if err := c.do(o, id); err != nil {
				t.Fatal(err)
			}
			before := snapshot(t, o.Store)
			a := o.work(true)
			a.Allowed = func() error { return errors.New("asked, although something is in the way") }
			_, err := o.Accept(ctx, id, a)
			if left := new(LeftError); !errors.As(err, &left) || !strings.Contains(left.Why, c.want) {
				t.Errorf("%v, want %s", err, c.want)
			}
			if snapshot(t, o.Store) != before {
				t.Error("it changed something")
			}
		})
	}
	// An unknown stage is no last stage.
	o := newOwned(t, bugs, "tickets: {stages: [build, test]}\n")
	id := o.held("stage:nope").ID
	if _, err := o.Accept(ctx, id, o.work(true)); err == nil || !strings.Contains(err.Error(), "isn't in tickets.stages") {
		t.Error(err)
	}
	// Whether it is allowed is asked at the end, and changes nothing by itself.
	o = newOwned(t, bugs, "")
	id = o.held().ID
	a, no := o.work(true), errors.New("not now")
	a.Allowed = func() error { return no }
	before := snapshot(t, o.Store)
	if _, err := o.Accept(ctx, id, a); !errors.Is(err, no) || snapshot(t, o.Store) != before {
		t.Error(err)
	}
}

func TestTakeBack(t *testing.T) {
	ctx, none := t.Context(), ticket.Guard{}
	o := newOwned(t, bugs, "")
	mine := o.held()
	if done, err := o.TakeBack(ctx, mine.ID, "r1", "", "cap"); done || err != nil {
		t.Fatal("released what the operator approved", err)
	}
	tk := mustCreate(t, o.Store, Operator, New{Title: "b", Type: "bug"})
	tk, err := o.Approve(ctx, Settings, tk.ID, "fix", none)
	o.must(tk, err)
	o.must(o.Claim(ctx, run2, tk.ID, rev(tk)))
	if done, err := o.TakeBack(ctx, tk.ID, "r1", "", "cap"); done || err != nil {
		t.Fatal("released the ticket of another run", err)
	}
	if done, err := o.TakeBack(ctx, tk.ID, "r2", "", "The cap ended it"); !done || err != nil {
		t.Fatal(done, err)
	}
	got, err := o.Get(ctx, tk.ID)
	events, eerr := o.Events(ctx, tk.ID)
	if e := events[len(events)-1]; err != nil || eerr != nil || got.Status != StatusOpen || got.Assignee != "" || !slices.Contains(got.Labels, "approved") ||
		e.Kind != "release" || e.Actor != "settings" || !strings.Contains(string(e.Data), "The cap ended it") {
		t.Fatal(got, events, err, eerr)
	}
}
