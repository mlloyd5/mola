package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// console drives a dashboard over two native projects, api and web, one key
// at a time.
type console struct {
	t      *testing.T
	root   string
	m      dashboard
	stores map[string]*ticketdb.Store
}

func newConsole(t *testing.T) *console {
	t.Helper()
	c := &console{t: t, root: t.TempDir(), stores: map[string]*ticketdb.Store{}}
	for _, name := range []string{"api", "web"} {
		c.write(name+"/mola.yaml", "tickets: {prefix: "+name[:1]+"}\nroutes: [{match: {type: [bug, task]}, flow: fix}]")
		c.write(name+"/flows/fix.yaml", "trigger: {type: ticket}\nlimits: {objective_fields: [issue], max_objective_runs: 5}\nsteps:\n  s: {shell: 'true'}\n")
	}
	t.Setenv("MOLA_PROJECTS", filepath.Join(c.root, "projects.yaml"))
	for _, name := range []string{"api", "web"} {
		_, err := config.AddProject("", filepath.Join(c.root, name))
		c.check(err)
	}
	p, err := config.Load(filepath.Join(c.root, "api"))
	c.check(err)
	db, err := store.Open(filepath.Join(p.Settings.StateDir, "mola.db"))
	c.check(err)
	eng := &engine.Engine{Project: p, Store: db}
	sites, err := openSites(eng, false)
	c.check(err)
	t.Cleanup(func() {
		for _, s := range sites {
			s.close()
		}
		for _, s := range c.stores {
			s.Close()
		}
	})
	c.m = dashboard{ctx: t.Context(), eng: eng, sites: sites, width: 110, height: 24}
	return c
}

// store is the project's tickets, created on first use.
func (c *console) store(project string) *ticketdb.Store {
	c.t.Helper()
	if s := c.stores[project]; s != nil {
		return s
	}
	p, err := config.Load(filepath.Join(c.root, project))
	c.check(err)
	s, err := ticketdb.Open(ticketdb.Path(p), ticketdb.OptionsFor(p))
	c.check(err)
	c.stores[project] = s
	return s
}

// create makes a ticket in project as the operator.
func (c *console) create(project string, n ticketdb.New) ticketdb.Ticket {
	c.t.Helper()
	t, err := c.store(project).Create(c.t.Context(), ticketdb.Operator, n)
	c.check(err)
	return t
}

// get reads a ticket back from project.
func (c *console) get(project, id string) ticketdb.Ticket {
	c.t.Helper()
	t, err := c.store(project).Get(c.t.Context(), id)
	c.check(err)
	return t
}

func (c *console) check(err error) {
	c.t.Helper()
	if err != nil {
		c.t.Fatal(err)
	}
}

func (c *console) write(name, body string) {
	c.t.Helper()
	path := filepath.Join(c.root, name)
	c.check(os.MkdirAll(filepath.Dir(path), 0o700))
	c.check(os.WriteFile(path, []byte(body), 0o700))
}

func (c *console) update(msg tea.Msg) tea.Cmd {
	next, cmd := c.m.Update(msg)
	c.m = next.(dashboard)
	return cmd
}

func (c *console) refresh() string {
	c.t.Helper()
	c.update(loadBoard(c.t.Context(), c.m.sites))
	c.m.loading = false
	c.update(c.m.read()())
	return c.text()
}

func (c *console) text() string { return ansi.Strip(c.m.View().Content) }

func (c *console) press(key string) tea.Cmd {
	msg := tea.KeyPressMsg{Code: []rune(key)[0], Text: key}
	if key == "enter" {
		msg = tea.KeyPressMsg{Code: tea.KeyEnter}
	} else if key == "esc" {
		msg = tea.KeyPressMsg{Code: tea.KeyEscape}
	}
	return c.update(msg)
}

// decide presses key, confirms it, and applies the result.
func (c *console) decide(key string) {
	c.t.Helper()
	if c.press(key) != nil || c.m.confirm == nil {
		c.t.Fatalf("%s did not ask for confirmation:\n%s", key, c.text())
	}
	cmd := c.press("y")
	if cmd == nil || !c.m.busy {
		c.t.Fatalf("%s did not run", key)
	}
	c.update(cmd())
}

func (c *console) choose(label string) {
	c.t.Helper()
	i := slices.IndexFunc(c.m.screen.rows, func(e entry) bool { return strings.Contains(e.label, label) })
	if i < 0 {
		c.t.Fatalf("no row %q in:\n%s", label, c.text())
	}
	c.m.selectRow(i)
}

func (c *console) finish(db *store.Store, id, eventID, data, status, msg string) {
	c.t.Helper()
	fin := time.Now()
	r := &store.Run{ID: id, Flow: "fix", EventID: eventID, Event: data, Status: store.StatusRunning, StartedAt: fin.Add(-time.Minute)}
	c.check(db.CreateRun(c.t.Context(), r))
	r.Status, r.Error, r.FinishedAt = status, msg, &fin
	c.check(db.FinishRun(c.t.Context(), r))
}

func TestAttention(t *testing.T) {
	c := newConsole(t)
	ctx := t.Context()
	db := c.m.eng.Store
	if got := c.refresh(); !strings.Contains(got, "Nothing needs you.") {
		t.Fatal(got)
	}
	if _, err := os.Stat(filepath.Join(c.root, "web", ".mola")); !os.IsNotExist(err) {
		t.Fatal("looking at a project created state in it", err)
	}

	// Two tickets claimed by runs: one finished, one failed.
	claimed := func(title, run string) ticketdb.Ticket {
		tk := c.create("api", ticketdb.New{Title: title, Type: "bug", Labels: []string{"approved"}})
		tk, err := c.store("api").Claim(ctx, ticketdb.Actor{Run: run}, tk.ID, "1")
		c.check(err)
		return tk
	}
	a1, a2 := claimed("Done one", "ticket-run"), claimed("Failed one", "lost-run")
	c.finish(db, "bad-run", "manual:1", "{}", store.StatusFailed, "tests broke")
	c.finish(db, "ticket-run", a1.ID+"@1", `{"issue":"`+a1.ID+`"}`, store.StatusSucceeded, "")
	c.finish(db, "lost-run", a2.ID+"@1", `{"issue":"`+a2.ID+`"}`, store.StatusFailed, "boom")
	// A worker that stopped without reporting back.
	c.check(db.Enqueue(ctx, "fix", "", "", []event.Event{{ID: "stuck"}}))
	claim, err := db.Claim(ctx, "fix")
	c.check(err)
	run := &store.Run{ID: "stuck-run", Flow: "fix", EventID: "stuck", Event: "{}", Status: store.StatusRunning, StartedAt: time.Now()}
	c.check(db.StartRun(ctx, run, claim.Token))
	fin := time.Now()
	run.Status, run.Error, run.FinishedAt = store.StatusFailed, "timed out", &fin
	c.check(db.Finalize(ctx, run, nil, true))

	c.create("web", ticketdb.New{Title: "Odd type", Type: "chore", Labels: []string{"approved"}})
	c.create("web", ticketdb.New{Title: "Draft", Type: "task"})
	c.create("web", ticketdb.New{Title: "Unapproved and unrouted", Type: "chore"})
	webBefore, err := c.store("web").List(ctx)
	c.check(err)
	c.refresh()
	var kinds []string
	for _, r := range c.m.screen.rows {
		kinds = append(kinds, strings.Fields(r.label)[0])
	}
	// The run behind a2 appears once, as the ticket.
	if want := []string{"interrupted", "failed", "failed", "review", "unrouted", "approval"}; !slices.Equal(kinds, want) {
		t.Fatalf("got %v, want %v\n%s", kinds, want, c.text())
	}

	// Declining does nothing; accepting acts on the right project.
	c.choose("manual:1")
	c.press("x")
	if c.press("n") != nil || c.m.confirm != nil {
		t.Fatal("declining still acted")
	}
	c.decide("x")
	if got := c.refresh(); strings.Contains(got, "manual:1") {
		t.Fatal("dismissed run still listed", got)
	}
	c.choose("stuck")
	c.decide("r")
	if d, err := db.Delivery(ctx, "fix", "stuck"); err != nil || d.State != "queued" {
		t.Fatal(d, err)
	}
	// A run opens in its own project, and esc returns to the same row.
	c.refresh()
	c.choose(a1.ID)
	c.press("t")
	if c.m.run != "ticket-run" {
		t.Fatal("timeline not opened", c.m.run)
	}
	key := c.m.back
	c.press("esc")
	c.refresh()
	if c.m.run != "" || c.m.selected != key {
		t.Fatal("did not return to the row", c.m.selected)
	}
	c.choose(a1.ID)
	c.decide("c")
	c.choose(a2.ID)
	c.decide("r")
	if got := c.get("api", a1.ID); got.Status != ticketdb.StatusClosed || got.Revision != 3 {
		t.Fatalf("complete: %+v %s", got, c.m.message)
	}
	if got := c.get("api", a2.ID); got.Status != ticketdb.StatusOpen || got.Assignee != "" || got.Revision != 3 {
		t.Fatalf("release: %+v %s", got, c.m.message)
	}
	if webAfter, err := c.store("web").List(ctx); err != nil || !slices.EqualFunc(webBefore, webAfter, func(a, b ticketdb.Ticket) bool { return a.Revision == b.Revision }) {
		t.Fatal("changed another project", err)
	}

	c.choose("to approve")
	c.press("enter")
	if c.m.tab != tabWork {
		t.Fatal("approval row should open Work")
	}
}

func TestWorkApprovesWhatWasRead(t *testing.T) {
	c := newConsole(t)
	ctx := t.Context()
	draft := c.create("web", ticketdb.New{Title: "Draft", Type: "task", Description: "line one\nhostile \x1b[2J line", Acceptance: "it works"})
	c.m.tab = tabWork
	if got := c.refresh(); !strings.Contains(got, "unapproved  → fix") {
		t.Fatal(got)
	}
	c.choose(draft.ID)
	c.press("enter")
	if got := c.m.View().Content; !strings.Contains(got, "line one") || !strings.Contains(got, "it works") || strings.Contains(got, "\x1b[2J") {
		t.Fatal(got)
	}
	c.press("esc")

	// Edited after the operator read it.
	text := "delete everything"
	_, err := c.store("web").Edit(ctx, ticketdb.Operator, draft.ID, ticket.Guard{}, ticketdb.Edit{Description: &text})
	c.check(err)
	c.decide("a")
	if got := c.get("web", draft.ID); !strings.Contains(c.m.message, "changed since you read it") || slices.Contains(got.Labels, "approved") {
		t.Fatal(c.m.message, got.Labels)
	}
	c.refresh()
	c.press("enter")
	c.press("esc")
	c.decide("a")
	if got := c.get("web", draft.ID); !slices.Equal(got.Labels, []string{"approved"}) {
		t.Fatal(got.Labels, c.m.message)
	}
	if got := c.refresh(); !strings.Contains(got, "routed      → fix") {
		t.Fatal(got)
	}
	c.decide("h")
	if got := c.get("web", draft.ID); len(got.Labels) != 0 {
		t.Fatal(got.Labels, c.m.message)
	}
}

// The dashboard reads tickets every second, so an edit soon reaches the row,
// but not the text the operator read. Approve and complete are refused until
// they read it again, on either screen.
func TestDecisionsNeedTheTextThatWasRead(t *testing.T) {
	c := newConsole(t)
	ctx := t.Context()
	draft := c.create("web", ticketdb.New{Title: "Rotate logs", Type: "task", Description: "weekly"})
	other := c.create("web", ticketdb.New{Title: "Other", Type: "task"})
	done := c.create("api", ticketdb.New{Title: "Done one", Type: "bug", Labels: []string{"approved"}, Acceptance: "it works"})
	_, err := c.store("api").Claim(ctx, ticketdb.Actor{Run: "ticket-run"}, done.ID, "1")
	c.check(err)
	c.finish(c.m.eng.Store, "ticket-run", done.ID+"@1", `{"issue":"`+done.ID+`"}`, store.StatusSucceeded, "")
	read := func(id string) {
		t.Helper()
		c.choose(id)
		c.press("enter")
		if c.m.text == nil {
			t.Fatal("no text for", id, c.text())
		}
		c.press("esc")
	}
	edit := func(project, id string, e ticketdb.Edit) {
		t.Helper()
		_, err := c.store(project).Edit(ctx, ticketdb.Operator, id, ticket.Guard{}, e)
		c.check(err)
	}
	refused := func(id, key string) {
		t.Helper()
		c.refresh()
		c.choose(id)
		if c.press(key) != nil || c.m.confirm != nil || !strings.Contains(c.text(), id+" changed since you read it; press enter to read it again") {
			t.Fatalf("%s on %s:\n%s", key, id, c.text())
		}
	}

	c.m.tab = tabWork
	c.refresh()
	read(draft.ID)
	read(done.ID)
	read(other.ID) // reading another doesn't forget the first
	text, more := "delete all logs", "and it is fast"
	edit("web", draft.ID, ticketdb.Edit{Description: &text})
	edit("api", done.ID, ticketdb.Edit{Acceptance: &more})
	refused(draft.ID, "a")
	refused(done.ID, "c")
	// Attention lists the same ticket under another row.
	c.m.tab = tabAttention
	c.m.screen = snapshot{}
	refused(done.ID, "c")
	// Releasing doesn't depend on the text.
	if c.press("r"); c.m.confirm == nil {
		t.Fatal("release was refused:", c.text())
	}
	c.press("n")

	read(done.ID)
	c.decide("c")
	if got := c.get("api", done.ID); got.Status != ticketdb.StatusClosed {
		t.Fatal(got.Status, c.m.message)
	}
	c.m.tab = tabWork
	c.refresh()
	read(draft.ID)
	c.decide("a")
	if got := c.get("web", draft.ID); !slices.Contains(got.Labels, "approved") {
		t.Fatal(got.Labels, c.m.message)
	}
}

// A ticket already in the inbox is found by its event ID.
func TestWorkFindsQueuedTicket(t *testing.T) {
	c := newConsole(t)
	tk := c.create("api", ticketdb.New{Title: "Queued", Description: "d", Type: "bug", Labels: []string{"approved"}})
	c.m.tab = tabWork
	if got := c.refresh(); !strings.Contains(got, "routed      → fix") {
		t.Fatal(got)
	}
	src := c.store("api").Source()
	ev := tk.Common().Event(src.EventID(tk.Common()), ticket.Decision{})
	c.check(c.m.eng.Store.Enqueue(t.Context(), "fix", "", "", []event.Event{ev}))
	if got := c.refresh(); !strings.Contains(got, "queued") || strings.Contains(got, "routed      → fix") {
		t.Fatal(got)
	}
}

func TestBrokenProjectAndSwitching(t *testing.T) {
	c := newConsole(t)
	c.refresh()
	c.m.tab = tabRuns
	c.press("o")
	if c.m.project() != "web" {
		t.Fatal("did not switch", c.m.project())
	}
	c.press("o")
	if c.m.project() != "api" {
		t.Fatal("did not wrap around", c.m.project())
	}

	c2 := newConsole(t)
	c2.write("web/mola.yaml", "nonsense: true")
	got := c2.refresh()
	if !strings.Contains(got, "broken") || !strings.Contains(got, "web") {
		t.Fatal(got)
	}
	c2.write("web/mola.yaml", "agents: {}")
	c2.check(os.Remove(filepath.Join(c2.root, "web/flows/fix.yaml")))
	if got := c2.refresh(); !strings.Contains(got, "Nothing needs you.") {
		t.Fatal("did not recover", got)
	}
}

func TestConfirmationFitsNarrowTerminal(t *testing.T) {
	c := newConsole(t)
	c.m.width, c.m.height = 60, 14
	long := "Worker stopped and effects checked? Run #123 again from the start?"
	c.m.screen = snapshot{rows: []entry{{key: "x", label: "x", actions: []action{{key: "r", ask: long}}}}}
	c.press("r")
	got := strings.Join(strings.Fields(c.text()), " ")
	if !strings.Contains(got, long) || !strings.Contains(got, "y yes any other key cancels") {
		t.Fatal(got)
	}
	if n := len(strings.Split(c.text(), "\n")); n != 14 {
		t.Fatal("height", n)
	}
	// The longest ticket question, with a run's filed tickets left open.
	c.press("esc")
	long = "Release mo-abcd? If still approved, it will run again." + filedStayOpen(12)
	c.m.screen.rows[0].actions[0].ask = long
	c.press("r")
	if got := strings.Join(strings.Fields(c.text()), " "); !strings.Contains(got, long) {
		t.Fatal(got)
	}
}
