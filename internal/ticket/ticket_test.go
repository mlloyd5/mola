package ticket

import (
	"context"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
)

// fake is an in-memory Source that records writes.
type fake struct {
	tickets map[string]Ticket
	writes  []string
	guarded []Guard
}

func (f *fake) List(context.Context, ...string) ([]Ticket, error) { return nil, nil }
func (f *fake) Ready(context.Context) ([]Ticket, error)           { return nil, nil }
func (f *fake) Show(_ context.Context, id string) (Ticket, error) {
	t := f.tickets[id]
	t.Revision = "7"
	return t, nil
}
func (f *fake) Approve(_ context.Context, id, flow string, g Guard) error {
	f.writes, f.guarded = append(f.writes, "approve "+id+" for "+flow), append(f.guarded, g)
	return nil
}
func (f *fake) RemoveLabel(_ context.Context, id, label string, g Guard) error {
	f.writes, f.guarded = append(f.writes, "remove "+id+" "+label), append(f.guarded, g)
	return nil
}
func (f *fake) Update(_ context.Context, id string, g Guard, c Change) error {
	w := "update " + id
	if c.Status != nil {
		w += " status=" + *c.Status
	}
	if c.Assignee != nil {
		w += " assignee=" + *c.Assignee
	}
	if c.Note != "" {
		w += " note=" + c.Note
	}
	f.writes, f.guarded = append(f.writes, w), append(f.guarded, g)
	return nil
}

// EventID moves with the title and labels, as a real source's moves with
// every change.
func (f *fake) EventID(t Ticket) string {
	return t.ID + "@" + t.Title + "|" + strings.Join(t.Labels, ",")
}
func (f *fake) Close() error { return nil }

func project() *config.Project {
	return &config.Project{
		Tickets: config.Tickets{ApproveLabel: "approved"},
		Routes: []config.Route{
			{Match: &config.Match{Labels: config.List[string]{"urgent"}}, Flow: "hotfix"},
			{Match: &config.Match{}, Flow: "fix"},
		},
	}
}

func TestApprove(t *testing.T) {
	ctx := t.Context()
	p := project()
	seen := Ticket{ID: "w-1", Title: "T", Status: "open"}
	for name, now := range map[string]Ticket{
		"text":     {ID: "w-1", Title: "edited", Status: "open"},
		"status":   {ID: "w-1", Title: "T", Status: "in_progress"},
		"assignee": {ID: "w-1", Title: "T", Status: "open", Assignee: "someone"},
		"labels":   {ID: "w-1", Title: "T", Status: "open", Labels: []string{"urgent"}},
	} {
		f := &fake{tickets: map[string]Ticket{"w-1": now}}
		if err := Approve(ctx, f, p, nil, seen, Decide(p, seen, true)); err == nil {
			t.Errorf("approved after a change to its %s", name)
		}
		if f.writes != nil {
			t.Errorf("a refused approval wrote %v", f.writes)
		}
	}

	f := &fake{tickets: map[string]Ticket{"w-1": seen}}
	if err := Approve(ctx, f, p, nil, seen, Decide(p, seen, true)); err != nil {
		t.Fatal(err)
	}
	if f.writes[0] != "approve w-1 for fix" || f.guarded[0] != (Guard{Revision: "7"}) {
		t.Fatal("approval not guarded by the revision read:", f.writes, f.guarded)
	}
}

// Only open tickets wait for the council; it never judges the others.
func TestDecideWaitsForTheCouncilOnlyWhileOpen(t *testing.T) {
	p := project()
	p.Routes[1].Match.Council = map[string]config.List[string]{"effort": {"easy"}}
	for _, c := range []struct {
		t     Ticket
		ready bool
		state string
		why   string
	}{
		{Ticket{Status: "open"}, true, Triaging, "rule 2 is waiting for the council"},
		{Ticket{Status: "open"}, false, Triaging, "rule 2 is waiting for the council"}, // blocked
		{Ticket{Status: "open", Assignee: "someone"}, false, Triaging, "rule 2 is waiting for the council"},
		{Ticket{Status: "deferred"}, false, Waiting, "status is deferred"},
		{Ticket{Status: "in_progress", Assignee: "mola:r1"}, false, Waiting, "status is in_progress"},
		{Ticket{Status: "closed"}, false, Waiting, "status is closed"},
	} {
		c.t.Council.Stuck = true
		if d := Decide(p, c.t, c.ready); d.State != c.state || d.Why != c.why || d.Flow != "" || d.Stuck != (c.state == Triaging) {
			t.Errorf("%+v: %+v", c.t, d)
		}
	}
}

func TestCompleteCloseReleaseHold(t *testing.T) {
	ctx := t.Context()
	seen := Ticket{ID: "w-1", Title: "T", Status: "in_progress", Assignee: "mola:r1"}

	f := &fake{tickets: map[string]Ticket{"w-1": {ID: "w-1", Title: "new requirement", Status: "in_progress", Assignee: "mola:r1"}}}
	if err := Complete(ctx, f, seen, "r1"); err == nil || !strings.Contains(err.Error(), "changed since") || f.writes != nil {
		t.Fatal("completed an edited ticket:", err, f.writes)
	}

	f = &fake{tickets: map[string]Ticket{"w-1": seen}}
	if err := Complete(ctx, f, seen, "r1"); err != nil {
		t.Fatal(err)
	}
	g := f.guarded[0]
	if f.writes[0] != "update w-1 status=closed note=Operator accepted Mola run r1" ||
		g.Revision != "7" || *g.Status != "in_progress" || *g.Assignee != "mola:r1" {
		t.Fatal(f.writes, g)
	}

	f = &fake{tickets: map[string]Ticket{"w-1": seen}}
	if err := Close(ctx, f, seen, "not wanted"); err != nil {
		t.Fatal(err)
	}
	g = f.guarded[0]
	if f.writes[0] != "update w-1 status=closed note=not wanted" || g.Revision != "7" || *g.Status != "in_progress" || *g.Assignee != "mola:r1" {
		t.Fatal(f.writes, g)
	}
	f = &fake{tickets: map[string]Ticket{"w-1": {ID: "w-1", Title: "new requirement", Status: "in_progress", Assignee: "mola:r1"}}}
	if err := Close(ctx, f, seen, "not wanted"); err == nil || !strings.Contains(err.Error(), "changed since") || f.writes != nil {
		t.Fatal("closed an edited ticket:", err, f.writes)
	}

	f = &fake{}
	if err := Release(ctx, f, seen); err != nil {
		t.Fatal(err)
	}
	g = f.guarded[0]
	if f.writes[0] != "update w-1 status=open assignee=" || g.Revision != "" || *g.Status != "in_progress" || *g.Assignee != "mola:r1" {
		t.Fatal(f.writes, g)
	}

	f = &fake{}
	if err := Hold(ctx, f, "approved", "w-1"); err != nil {
		t.Fatal(err)
	}
	if f.writes[0] != "remove w-1 approved" || f.guarded[0] != (Guard{}) {
		t.Fatal(f.writes, f.guarded)
	}
}

// A council never judges an epic either, so this comes before any rule.
func TestEpicsNeverRun(t *testing.T) {
	d := Decide(project(), Ticket{ID: "t-1", Type: "epic", Status: "open", Labels: []string{"approved", "urgent"}, ApprovedFlow: "hotfix"}, true)
	if d.State != Waiting || d.Flow != "" || !strings.HasPrefix(d.Why, "epic") {
		t.Errorf("%+v", d)
	}
}

func TestEventNamesPlanFields(t *testing.T) {
	data := Ticket{ID: "t-1", Labels: []string{"check:unit", "plan:csv", "stage:build"}, Epic: "t-0"}.Event("t-1@1", Decision{}).Data
	for k, want := range map[string]string{"plan": "csv", "check": "unit", "stage": "build", "epic": "t-0"} {
		if data[k] != want {
			t.Errorf("%s = %v, want %s", k, data[k], want)
		}
	}
	data = Ticket{ID: "t-1"}.Event("t-1@1", Decision{}).Data
	for _, k := range []string{"plan", "check", "stage", "epic"} {
		if data[k] != "" {
			t.Errorf("without one, %s = %v", k, data[k])
		}
	}
}
