package plan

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
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// bench is a project with one plan, x.
type bench struct {
	t   *testing.T
	p   *config.Project
	ran []string // tickets with a run
}

func newBench(t *testing.T) *bench {
	p := testProject()
	p.Dir = t.TempDir()
	p.Settings.StateDir = filepath.Join(p.Dir, ".mola")
	p.Tickets.Prefix = "t"
	if err := os.Mkdir(filepath.Join(p.Dir, Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	return &bench{t: t, p: p}
}

func (b *bench) write(text string) {
	b.t.Helper()
	if err := os.WriteFile(filepath.Join(b.p.Dir, Dir, "x.md"), []byte(text), 0o644); err != nil {
		b.t.Fatal(err)
	}
}

func (b *bench) worked(_ context.Context, ids []string) ([]string, error) {
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !slices.Contains(b.ran, id) }), nil
}

func (b *bench) options() ticketdb.Options { return ticketdb.OptionsFor(b.p) }

func (b *bench) diff() *Change {
	b.t.Helper()
	c, ps, err := Diff(b.t.Context(), b.p, b.options(), b.worked, "x")
	if err != nil || Failed(ps) {
		b.t.Fatal(err, ps)
	}
	return c
}

// apply writes text and applies it, and returns the lines it showed.
func (b *bench) apply(text string) []string {
	b.t.Helper()
	b.write(text)
	c := b.diff()
	if _, err := c.Apply(b.t.Context()); err != nil {
		b.t.Fatal(err)
	}
	return c.Lines()
}

func (b *bench) store() *ticketdb.Store {
	b.t.Helper()
	s, err := ticketdb.OpenExisting(ticketdb.Path(b.p), b.options())
	if err != nil {
		b.t.Fatal(err)
	}
	b.t.Cleanup(func() { s.Close() })
	return s
}

func (b *bench) applied() Tickets {
	b.t.Helper()
	ts, err := Applied(b.t.Context(), b.store(), "x")
	if err != nil {
		b.t.Fatal(err)
	}
	return ts
}

func (b *bench) approve(id string) {
	b.t.Helper()
	if _, err := b.store().Approve(b.t.Context(), ticketdb.Operator, id, "build", ticket.Guard{}); err != nil {
		b.t.Fatal(err)
	}
}

func has(lines []string, want string) bool {
	return slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, want) })
}

const twoTasks = head + `## Problem
Numbers are copied by hand.

## Tasks

### docs: Say how
type: feature
after: api

### api: Add it
priority: 1
files: [a.go]
labels: [web]
check: unit

Do it.

Done when: it works
`

func TestApplyCreates(t *testing.T) {
	b := newBench(t)
	b.write(twoTasks)
	c := b.diff()
	if _, err := os.Stat(ticketdb.Path(b.p)); err == nil {
		t.Error("looking at the difference made a ticket database")
	}
	if n, m := c.Counts(); c.Empty() || n != 3 || m != 0 {
		t.Error(c.Empty(), n, m)
	}
	want := []string{
		"+ epic  Export",
		"+ docs  Say how  feature P2  → build  after api · labels stage:build · line 9",
		"+ api   Add it   task P1     → build  check unit · labels web, stage:build · line 13",
	}
	if !slices.Equal(c.Lines(), want) {
		t.Errorf("got  %q\nwant %q", c.Lines(), want)
	}
	epic, err := c.Apply(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ts := b.applied()
	if ts.Epic.ID != epic || ts.Epic.Title != "Export" || ts.Epic.Description != "## Problem\n\nNumbers are copied by hand." || ts.Hash != c.Plan.Hash {
		t.Errorf("%+v", ts)
	}
	api, docs := ts.Tasks["api"], ts.Tasks["docs"]
	if api.Description != "Do it.\n\nFiles: a.go" || api.Acceptance != "it works" || api.Priority != 1 ||
		!slices.Equal(api.Labels, []string{"check:unit", "plan:x", "stage:build", "task:api", "web"}) || api.Common().Epic != epic {
		t.Errorf("%+v", api)
	}
	if !slices.Contains(docs.Links, ticketdb.Link{Kind: ticketdb.WaitsFor, Other: api.ID}) || docs.ApprovedFlow != "" {
		t.Errorf("%+v", docs)
	}
	if c := b.diff(); !c.Empty() || len(c.Lines()) > 0 {
		t.Errorf("a second look differs: %q", c.Lines())
	}
}

func TestReapply(t *testing.T) {
	b := newBench(t)
	b.apply(twoTasks)
	was := b.applied()
	ctx, s := t.Context(), b.store()
	// What the operator added by hand stays.
	other, err := s.Create(ctx, ticketdb.Operator, ticketdb.New{Title: "elsewhere"})
	if err != nil {
		t.Fatal(err)
	}
	api := was.Tasks["api"].ID
	if _, err := s.AddLabel(ctx, ticketdb.Operator, api, "mine", ticket.Guard{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Link(ctx, ticketdb.Operator, api, ticketdb.WaitsFor, other.ID, ticket.Guard{}); err != nil {
		t.Fatal(err)
	}
	b.approve(api)

	// The order of the two tasks turns around, and one comes between.
	lines := b.apply(strings.NewReplacer(
		"after: api\n", "", "labels: [web]\ncheck: unit\n", "labels: [ui]\nafter: [docs, more]\n",
		"Do it.\n", "Do it all.\n", "title: Export", "title: Exports").Replace(twoTasks) + "\n### more: Extra\n")
	for _, want := range []string{"+ more  Extra", "~ epic", "    title: Export → Exports", "~ docs", "    - after api", "~ api (" + api + "), which will need approving again",
		"      - Do it.", "      + Do it all.", "    + label ui", "    - label check:unit", "    - label web", "    + after docs", "    + after more"} {
		if !has(lines, want) {
			t.Errorf("no %q in\n%s", want, strings.Join(lines, "\n"))
		}
	}
	if has(lines, "mine") || has(lines, other.ID) {
		t.Errorf("%q", lines)
	}
	now := b.applied()
	got := now.Tasks["api"]
	if !slices.Equal(got.Labels, []string{"mine", "plan:x", "stage:build", "task:api", "ui"}) || len(got.Links) != 4 {
		t.Errorf("%+v", got)
	}
	if now.Epic.ID != was.Epic.ID || now.Epic.Title != "Exports" || now.Tasks["docs"].ID != was.Tasks["docs"].ID {
		t.Errorf("%+v", now)
	}
	if c := b.diff(); !c.Empty() {
		t.Errorf("%q", c.Lines())
	}
}

func TestReapplyLeavesStartedAndRemovedTasks(t *testing.T) {
	b := newBench(t)
	b.apply(twoTasks + "\n### gone: Not needed\n\n### shut: Closed one\n")
	was, ctx, s := b.applied(), t.Context(), b.store()
	api := was.Tasks["api"].ID
	b.approve(api)
	tk, err := s.Get(ctx, api)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(ctx, ticketdb.Actor{Run: "r1"}, api, tk.Common().Revision); err != nil {
		t.Fatal(err)
	}
	// Released, it has still been worked on.
	if _, err := s.Release(ctx, ticketdb.Operator, api, ticket.Guard{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CloseTicket(ctx, ticketdb.Operator, was.Tasks["shut"].ID, ticket.Guard{}, false, ""); err != nil {
		t.Fatal(err)
	}
	was = b.applied()
	lines := b.apply(strings.Replace(twoTasks, "Do it.", "Do it all.", 1) + "\n### shut: Closed two\n")
	for _, want := range []string{"= api (" + api + ") has been started", "= gone (" + was.Tasks["gone"].ID + ") is no longer in the file", "= shut (" + was.Tasks["shut"].ID + ") is closed"} {
		if !has(lines, want) {
			t.Errorf("no %q in %q", want, lines)
		}
	}
	now := b.applied()
	for key, m := range was.Tasks {
		if now.Tasks[key].Revision != m.Revision {
			t.Errorf("%s was changed", key)
		}
	}
}

// Links that the operator added between a plan's own tasks stay, whatever the
// file says later, and those of the file go when it drops them.
func TestReapplyKeepsLinksMadeByHand(t *testing.T) {
	b := newBench(t)
	three := tasks("### a: x\n\n### b: x\n\n### c: x\nafter: a\n")
	b.apply(three)
	ts, s := b.applied(), b.store()
	id := func(key string) string { return ts.Tasks[key].ID }
	link := func(from, to string) {
		t.Helper()
		if _, err := s.Link(t.Context(), ticketdb.Operator, id(from), ticketdb.WaitsFor, id(to), ticket.Guard{}); err != nil {
			t.Fatal(err)
		}
	}
	waits := func(want ...string) {
		t.Helper()
		var got []string
		for _, l := range b.applied().Tasks["c"].Links {
			if l.Kind == ticketdb.WaitsFor {
				got = append(got, l.Other)
			}
		}
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("c waits for %q, want %q", got, want)
		}
	}
	link("c", "b")
	if c := b.diff(); !c.Empty() || len(c.Lines()) > 0 {
		t.Errorf("the file is unchanged: %q", c.Lines())
	}
	b.apply(strings.Replace(three, "after: a\n", "\nMore.\n", 1))
	waits(id("b"))
	// Taken off and put back by hand, a link isn't the file's any more.
	b.apply(three)
	waits(id("a"), id("b"))
	if _, err := s.Unlink(t.Context(), ticketdb.Operator, id("c"), ticketdb.WaitsFor, id("a"), ticket.Guard{}); err != nil {
		t.Fatal(err)
	}
	link("c", "a")
	b.apply(strings.Replace(three, "after: a\n", "", 1))
	waits(id("a"), id("b"))
}

// A started task whose text is the file's shows nothing, whatever stage it is
// in, and one that differs says so.
func TestStartedTaskWithTheFilesText(t *testing.T) {
	for name, start := range map[string]func(b *bench, id string){
		"claimed": func(b *bench, id string) {
			b.approve(id)
			tk, _ := b.store().Get(t.Context(), id)
			if _, err := b.store().Claim(t.Context(), ticketdb.Actor{Run: "r1"}, id, tk.Common().Revision); err != nil {
				t.Fatal(err)
			}
		},
		"run without a claim": func(b *bench, id string) { b.ran = []string{id} },
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			b.apply(twoTasks)
			api := b.applied().Tasks["api"].ID
			start(b, api)
			if c := b.diff(); !c.Empty() || len(c.Lines()) > 0 {
				t.Errorf("the file is unchanged: %q", c.Lines())
			}
			b.write(strings.Replace(twoTasks, "Do it.", "Do it all.", 1))
			if c := b.diff(); !c.Empty() || !has(c.Lines(), "= api ("+api+") has been started") {
				t.Errorf("%q", c.Lines())
			}
		})
	}
}

// A stage the operator set by hand stays unless the file names one.
func TestStageSetByHand(t *testing.T) {
	b := newBench(t)
	b.apply(tasks("### a: x\n"))
	ctx, s, id := t.Context(), b.store(), b.applied().Tasks["a"].ID
	if _, err := s.AddLabel(ctx, ticketdb.Operator, id, "stage:review", ticket.Guard{}); err != nil {
		t.Fatal(err)
	}
	stages := func(want ...string) {
		t.Helper()
		got := slices.DeleteFunc(slices.Clone(b.applied().Tasks["a"].Labels), func(l string) bool { return !isStage(l) })
		if !slices.Equal(got, want) {
			t.Errorf("stages %q, want %q", got, want)
		}
	}
	// Two stages would stop mola advance, so the one apply added goes.
	b.apply(tasks("### a: x\n"))
	stages("stage:review")
	if c := b.diff(); !c.Empty() || len(c.Lines()) > 0 {
		t.Errorf("the file is unchanged: %q", c.Lines())
	}
	b.apply(tasks("### a: x\nlabels: [\"stage:build\"]\n"))
	stages("stage:build")
}

// Advancing moves the stage on from the file's, which is no difference.
func TestStageMayMoveOn(t *testing.T) {
	b := newBench(t)
	b.apply(tasks("### a: x\n"))
	ctx, s, id := t.Context(), b.store(), b.applied().Tasks["a"].ID
	b.approve(id)
	tk, _ := s.Get(ctx, id)
	if _, err := s.Claim(ctx, ticketdb.Actor{Run: "r1"}, id, tk.Common().Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Advance(ctx, ticketdb.Operator, id, ticket.Guard{}, "build", "review", ""); err != nil {
		t.Fatal(err)
	}
	if c := b.diff(); len(c.Lines()) > 0 {
		t.Errorf("%q", c.Lines())
	}
}

func TestApplyRefusesWhatWasntShown(t *testing.T) {
	ctx := t.Context()
	for name, change := range map[string]func(b *bench){
		"file":     func(b *bench) { b.write(twoTasks + "\n") },
		"no file":  func(b *bench) { os.Remove(filepath.Join(b.p.Dir, Rel("x"))) },
		"a run":    func(b *bench) { b.ran = []string{b.applied().Tasks["api"].ID} },
		"a ticket": func(b *bench) { b.approve(b.applied().Tasks["api"].ID) },
		"the epic": func(b *bench) {
			if _, err := b.store().Note(ctx, ticketdb.Operator, b.applied().Epic.ID, "x"); err != nil {
				t.Fatal(err)
			}
		},
		"applied by another": func(b *bench) {
			if _, err := b.diff().Apply(ctx); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			b.apply(strings.Replace(twoTasks, "Do it.", "Did it.", 1))
			b.write(twoTasks + "\n### new: One\n")
			c := b.diff()
			change(b)
			before := b.applied().revisions()
			if _, err := c.Apply(ctx); !errors.Is(err, ticket.ErrChanged) || !strings.Contains(err.Error(), "nothing was written") {
				t.Errorf("%v", err)
			}
			if after := b.applied().revisions(); len(after) != len(before) {
				t.Error("it wrote something")
			}
		})
	}
}

func TestTwoFirstApplies(t *testing.T) {
	b := newBench(t)
	b.write(twoTasks)
	one, two := b.diff(), b.diff()
	if _, err := one.Apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := two.Apply(t.Context()); !errors.Is(err, ticket.ErrChanged) {
		t.Error("a plan was applied twice:", err)
	}
}

func TestUnchangedTicketsRecordTheNewFile(t *testing.T) {
	b := newBench(t)
	b.apply(twoTasks)
	rev := b.applied().Epic.Revision
	b.apply(strings.Replace(twoTasks, "## Tasks", "## Open questions\n- Which?\n\n## Tasks", 1))
	now := b.applied()
	if now.Epic.Revision != rev+1 || now.Hash != b.diff().Plan.Hash {
		t.Errorf("%+v", now)
	}
	b.diff().Apply(t.Context())
	if got := b.applied().Epic.Revision; got != rev+1 {
		t.Error("applying the same file again wrote a note")
	}
}

func TestDiffRefusals(t *testing.T) {
	b := newBench(t)
	if _, _, err := Diff(t.Context(), b.p, b.options(), b.worked, "x"); err == nil || !strings.Contains(err.Error(), "mola plan new x") {
		t.Error(err)
	}
	if _, _, err := Diff(t.Context(), b.p, b.options(), b.worked, "../x"); err == nil {
		t.Error("a name with a path was accepted")
	}
	b.write(tasks("### a: x\nafter: b\n"))
	if c, ps, err := Diff(t.Context(), b.p, b.options(), b.worked, "x"); c != nil || err != nil || !Failed(ps) {
		t.Error(c, ps, err)
	}
	b.apply(twoTasks)
	ctx, s, ts := t.Context(), b.store(), b.applied()
	if _, err := s.CloseTicket(ctx, ticketdb.Operator, ts.Epic.ID, ticket.Guard{}, true, ""); err != nil {
		t.Fatal(err)
	}
	b.diff() // nothing to change is fine
	b.write(twoTasks + "\n### new: One\n")
	if _, _, err := Diff(ctx, b.p, b.options(), b.worked, "x"); err == nil || !strings.Contains(err.Error(), "mola ticket reopen "+ts.Epic.ID) {
		t.Error(err)
	}
}

// A run can file tickets with any label. They are no part of the plan.
func TestRunsTicketsAreNotThePlans(t *testing.T) {
	b := newBench(t)
	b.apply(twoTasks)
	ctx, s, ts := t.Context(), b.store(), b.applied()
	b.approve(ts.Tasks["api"].ID)
	tk, _ := s.Get(ctx, ts.Tasks["api"].ID)
	run := ticketdb.Actor{Run: "r1"}
	if _, err := s.Claim(ctx, run, tk.ID, tk.Common().Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, run, ticketdb.New{Title: "sneaky", Labels: []string{"plan:x", "task:docs"},
		Links: []ticketdb.Link{{Kind: ticketdb.DiscoveredFrom, Other: tk.ID}}}); err != nil {
		t.Fatal(err)
	}
	if got := b.applied(); len(got.Tasks) != 2 || got.Tasks["docs"].Title != "Say how" {
		t.Errorf("%+v", got)
	}
}

// Old text in a ticket may hold anything; the lines may not.
func TestLinesAreSafeToPrint(t *testing.T) {
	b := newBench(t)
	b.apply(tasks("### a: x\n\nold\n"))
	id := b.applied().Tasks["a"].ID
	text := "x\x1b[2J\u202ey\tz"
	if _, err := b.store().Edit(t.Context(), ticketdb.Operator, id, ticket.Guard{}, ticketdb.Edit{Description: &text}); err != nil {
		t.Fatal(err)
	}
	if lines := b.diff().Lines(); !has(lines, "- x?[2J?y z") {
		t.Errorf("%q", lines)
	}
}
