package main

import (
	"fmt"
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
	c.m = dashboard{ctx: t.Context(), eng: eng, sites: sites, width: 100, height: 24}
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

// ask presses key and waits for its question if that has to be read first.
func (c *console) ask(key string) {
	c.t.Helper()
	if cmd := c.press(key); cmd != nil && c.m.waiting {
		c.update(cmd())
	}
}

// decide presses key, confirms it, and applies the result.
func (c *console) decide(key string) {
	c.t.Helper()
	if c.ask(key); c.m.confirm == nil {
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
	c.check(db.Finalize(ctx, run, nil, true, nil))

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
	refused(draft.ID, "x")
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

// typeText sends text one key at a time, as a terminal would.
func (c *console) typeText(text string) {
	for _, r := range text {
		key := string(r)
		msg := tea.KeyPressMsg{Code: r, Text: key}
		if r == ' ' {
			msg = tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
		}
		c.update(msg)
	}
}

func (c *console) space() { c.update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}) }

func TestWorkClosesMarkedTickets(t *testing.T) {
	c := newConsole(t)
	var plan []ticketdb.Ticket
	for _, title := range []string{"Bad idea one", "Bad idea two", "Bad idea three"} {
		plan = append(plan, c.create("web", ticketdb.New{Title: title, Type: "task"}))
	}
	theirs := c.create("web", ticketdb.New{Title: "Someone has it", Type: "task", Labels: []string{"approved"}})
	_, err := c.store("web").Claim(t.Context(), ticketdb.Actor{Run: "elsewhere"}, theirs.ID, "1")
	c.check(err)
	keep := c.create("api", ticketdb.New{Title: "Keep this", Type: "task"})
	open := func() {
		t.Helper()
		for _, p := range plan {
			if got := c.get("web", p.ID); got.Status != ticketdb.StatusOpen || got.Revision != p.Revision {
				t.Fatalf("%s was changed: %+v", p.ID, got)
			}
		}
	}
	c.m.tab = tabWork
	c.refresh()

	// Space on the heading marks the project's tickets, and moves on.
	c.choose("web   ·")
	c.space()
	if got := c.m.markCount(); got != 4 {
		t.Fatal("marked", got, c.text())
	}
	if got := c.text(); !strings.Contains(got, "● ") || !strings.Contains(got, "4 marked") || !strings.Contains(got, "x close") {
		t.Fatal(got)
	}
	// q is text while typing, and esc cancels without writing.
	c.press("x")
	if c.m.confirm == nil || len(c.m.confirm.items) != 3 || !strings.Contains(c.m.confirm.ask, "1 other marked can't") {
		t.Fatal(c.m.confirm, c.text())
	}
	c.typeText("q")
	c.press("esc")
	if c.m.confirm != nil || c.m.markCount() != 4 {
		t.Fatal("esc did not cancel", c.text())
	}
	open()

	c.press("x")
	c.typeText("planner misread the spec")
	if got := c.text(); !strings.Contains(got, "reason, optional: planner misread the spec") {
		t.Fatal(got)
	}
	cmd := c.press("enter")
	if cmd == nil || !c.m.busy || c.m.marked != nil {
		t.Fatal("did not run")
	}
	c.update(cmd())
	for _, p := range plan {
		if got := c.get("web", p.ID); got.Status != ticketdb.StatusClosed {
			t.Fatalf("%s is %s: %s", p.ID, got.Status, c.m.message)
		}
		events, err := c.store("web").Events(t.Context(), p.ID)
		c.check(err)
		if last := events[len(events)-1]; !strings.Contains(string(last.Data), "Closed from the Mola dashboard without doing it: planner misread the spec") {
			t.Fatalf("%s: %+v", p.ID, last)
		}
	}
	if got := c.get("web", theirs.ID); got.Status != ticketdb.StatusInProgress || c.m.message != "Close: 3 done" {
		t.Fatal(got.Status, c.m.message)
	}

	// A reason that looks like a credential is refused before it is written.
	c.choose(keep.ID)
	c.press("x")
	c.typeText("token ghp_" + strings.Repeat("a", 36))
	if cmd := c.press("enter"); cmd != nil || c.m.confirm == nil || !strings.Contains(c.text(), "This looks like it contains a secret") {
		t.Fatal(c.text())
	}
	c.update(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	c.update(c.press("enter")())
	if got := c.get("api", keep.ID); got.Status != ticketdb.StatusClosed || c.m.message != "Closed "+keep.ID {
		t.Fatal(c.m.message, got)
	}
}

func (c *console) decideBatch(key string) tea.Cmd {
	c.t.Helper()
	c.ask(key)
	if c.m.confirm == nil {
		c.t.Fatalf("%s did not ask:\n%s", key, c.text())
	}
	for c.m.confirm.list != nil && !c.m.textEnd() {
		c.press("j")
	}
	cmd := c.press("y")
	if cmd == nil {
		c.t.Fatalf("%s did not run", key)
	}
	return cmd
}

// Two runs of one event fail the same way but are decided separately.
func TestFailedRunsOfOneEventMarkSeparately(t *testing.T) {
	c := newConsole(t)
	db := c.m.eng.Store
	c.finish(db, "run-one", "manual:1", "{}", store.StatusFailed, "broke")
	c.finish(db, "run-two", "manual:1", "{}", store.StatusFailed, "broke")
	c.refresh()
	c.m.selectRow(0)
	c.space()
	if got := c.m.markCount(); got != 1 || c.m.pos != 1 {
		t.Fatal("marked", got, "at", c.m.pos, c.text())
	}
	c.space()
	if got := c.m.markCount(); got != 2 {
		t.Fatal("marked", got, c.text())
	}
}

// listed asks about a list from a row, so y must wait for its last line.
func (c *console) listed(ask string, list ...string) {
	c.m.confirm, c.m.text = nil, nil
	c.m.screen = snapshot{rows: []entry{{key: "x", label: "x", actions: []action{{key: "f", ask: ask, list: list}}}}}
	c.press("f")
}

// Whatever the size of the question and the screen, y works only once every
// line of the list has been drawn.
func TestListIsReadToTheEndAtAnySize(t *testing.T) {
	c := newConsole(t)
	var list []string
	for i := range 12 {
		list = append(list, fmt.Sprintf("line-%02d", i))
	}
	long := strings.TrimSpace(strings.Repeat("a rather long question ", 7)) + "?"
	for _, width := range []int{40, 50, 100} {
		for height := 4; height < 24; height++ {
			c.m.width, c.m.height = width, height
			c.listed(long, list...)
			seen := c.text()
			for range 2 * len(list) {
				if c.m.textEnd() {
					break
				}
				if c.press("y") != nil || c.m.confirm == nil {
					t.Fatalf("%dx%d: y worked early", width, height)
				}
				c.press("j")
				seen += c.text()
			}
			if !c.m.textEnd() {
				if strings.Contains(seen, "line-") {
					t.Fatalf("%dx%d: the end can't be reached:\n%s", width, height, seen)
				}
				if height > 10 {
					t.Fatalf("%dx%d: no list:\n%s", width, height, seen)
				}
				continue // no room for any of it, so no y either
			}
			for _, l := range list {
				if !strings.Contains(seen, l) {
					t.Fatalf("%dx%d: y works, but %s was never on screen:\n%s", width, height, l, c.text())
				}
			}
		}
	}

	// Made narrower, the list is wrapped again and read again.
	c.m.width, c.m.height = 100, 24
	c.listed("Sure?", strings.Repeat("x", 80)+" the end")
	c.update(tea.WindowSizeMsg{Width: 40, Height: 24})
	if got := c.text(); !strings.Contains(got, "the end") {
		t.Fatal(got)
	}
}

// Under seven rows the key hints go first, and the row they act on stays.
func TestTinyTerminalKeepsTheSelectedRow(t *testing.T) {
	c := newConsole(t)
	c.m.screen = snapshot{rows: []entry{{key: "a", label: "first", detail: "why a"}, {key: "b", label: "second", detail: "why b"}}}
	c.press("j")
	for height, want := range map[int][]string{5: {"second", "why b"}, 6: {"second", "why b"}, 7: {"second", "why b", "quit"}} {
		c.m.height = height
		got := c.text()
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("height %d lacks %q:\n%s", height, w, got)
			}
		}
		if n := len(strings.Split(got, "\n")); n != height {
			t.Errorf("height %d drew %d lines", height, n)
		}
	}
}

// A long message wraps, so the end of it, often a log's path, can be read.
func TestLongMessageWraps(t *testing.T) {
	c := newConsole(t)
	c.m.width = 60
	c.m.message = strings.Repeat("reason ", 14) + "· log .mola/logs/x.log"
	if got := c.text(); !strings.Contains(got, ".mola/logs/x.log") || len(strings.Split(got, "\n")) != 24 {
		t.Fatal(got)
	}
	c.m.message = strings.Repeat("reason ", 90)
	if got := c.text(); strings.Count(got, "reason") > 3*9 || !strings.Contains(got, "…") {
		t.Fatal(got)
	}
}

// claim approves a ticket and gives it to a run, as the flow fix would.
func (c *console) claim(project, id, run string) {
	c.t.Helper()
	ctx, s := c.t.Context(), c.store(project)
	c.check(s.Source().Approve(ctx, id, "fix", ticket.Guard{}))
	_, err := s.Claim(ctx, ticketdb.Actor{Run: run}, id, c.get(project, id).Common().Revision)
	c.check(err)
}

// ended leaves a run of the flow fix that ended with a call's outcome and
// holds the ticket.
func (c *console) ended(project, id, run, status, outcome string) {
	c.t.Helper()
	ctx := c.t.Context()
	eng, err := c.m.sites[map[string]int{"api": 0, "web": 1}[project]].engine()
	c.check(err)
	r := &store.Run{ID: run, Flow: "fix", Event: `{"issue":"` + id + `"}`, Status: store.StatusRunning, StartedAt: time.Now()}
	c.check(eng.Store.CreateRun(ctx, r))
	c.claim(project, id, run)
	call := store.Invocation{RunID: run, Seq: 1, Branch: -1, Step: "s", Agent: "coder", Harness: "echo", Outcome: outcome, Known: true}
	c.check(eng.Store.StartInvocation(ctx, call))
	c.check(eng.Store.EndInvocation(ctx, call))
	fin := time.Now()
	r.Status, r.FinishedAt = status, &fin
	c.check(eng.Store.FinishRun(ctx, r))
}

// The list of a question replaces the rows, so it has to say itself which
// work is of a run that failed.
func TestAcceptingSaysThatTheRunFailed(t *testing.T) {
	c := newConsole(t)
	good := c.create("web", ticketdb.New{Title: "Good", Type: "task"})
	bad := c.create("web", ticketdb.New{Title: "Bad", Type: "task"})
	c.refresh()
	c.ended("web", good.ID, "run-good", store.StatusSucceeded, "ok")
	c.ended("web", bad.ID, "run-bad", store.StatusFailed, "violation")
	c.refresh()
	c.choose(bad.ID)
	c.ask("c")
	contains(t, c.text(), "Run run-bad ended failed (violation). Accept its work anyway, and close "+bad.ID+"?")
	c.press("esc")
	c.press("*")
	c.ask("c")
	contains(t, c.text(), "accept run run-good and close", "accept FAILED run run-bad (violation) and close", "1 of the 2 runs FAILED.")
}

// The reasons on the dashboard name its own keys, and a release says whether
// the ticket runs again.
func TestReasonsNameKeys(t *testing.T) {
	c := newConsole(t)
	tk := c.create("web", ticketdb.New{Title: "One", Type: "task"})
	c.refresh()
	c.m.tab = tabWork
	c.ended("web", tk.ID, "run-1", store.StatusSucceeded, "ok")
	c.refresh()
	c.choose(tk.ID)
	why := c.m.rows()[c.m.pos].why("n")
	contains(t, why, "its run finished", "c accepts it", "r lets it start again")
	if strings.Contains(why, "mola ") {
		t.Error(why)
	}
	c.ask("r")
	contains(t, strings.Join(strings.Fields(c.text()), " "), "It is still approved for fix, so mola serve, the next poll or n runs it again.")
	c.press("esc")

	c.check(ticket.Hold(t.Context(), c.store("web").Source(), "approved", tk.ID))
	c.refresh()
	c.choose(tk.ID)
	c.ask("r")
	contains(t, c.text(), "It needs your approval before it runs again.")
	c.yes()
	contains(t, c.m.message, "Released "+tk.ID, "n on Work approves it for fix and starts it")
}

// Screens with nothing on them say what would put something there.
func TestEmptyProjectsSayWhatToDo(t *testing.T) {
	c := newConsole(t)
	c.write("web/mola.yaml", "agents: {}")
	c.check(os.Remove(filepath.Join(c.root, "web/flows/fix.yaml")))
	c.m.tab = tabWork
	c.refresh()
	c.choose("api")
	contains(t, c.text(), "0 tickets", `mola ticket new "TITLE"`)
	c.choose("web")
	contains(t, c.text(), "no routes in mola.yaml", "Add one, such as routes:")

	c.write("api/plans/csv.md", threeTasks)
	c.m.tab = tabAttention
	contains(t, c.refresh(), "Nothing needs you. The plan csv isn't applied yet: 3 opens Plans")
	c.m.tab = tabWork
	c.refresh()
	c.choose("api")
	contains(t, c.text(), "3 Plans makes tickets of csv")

	// a does nothing for a plan with errors, so nothing says that it does.
	c.write("api/plans/csv.md", strings.Replace(threeTasks, "after: [a, b]", "after: [a, nowhere]", 1))
	c.m.tab = tabAttention
	c.refresh()
	contains(t, c.text(), "csv can't become tickets yet: 3 Plans shows the errors")
	c.m.tab = tabWork
	c.refresh()
	c.choose("api")
	if strings.Contains(c.text(), "tickets of csv") {
		t.Error(c.text())
	}
}

// What reviewers found stands at the top of the run's text, not as JSON.
func TestFindingsOnTheDashboard(t *testing.T) {
	c := newConsole(t)
	ctx, db := t.Context(), c.m.eng.Store
	c.check(db.CreateRun(ctx, &store.Run{ID: "run-1", Flow: "fix", Event: "{}", Status: store.StatusRunning, StartedAt: time.Now()}))
	_, err := db.AddReports(ctx, "run-1", 1, "look", []store.Report{
		{Branch: 0, Agent: "ada", Complete: true, Verdict: "needs-attention", Summary: "read it", Findings: []store.Finding{
			{Severity: "high", Title: "Loses a cent", File: "share.sh", Status: store.FindingCandidate},
			{Severity: "low", Title: "Made up", File: "none.sh", Status: store.FindingInvalid}}},
		{Branch: 1, Agent: "bob", Detail: "timed out"}})
	c.check(err)
	c.check(db.AddStep(ctx, &store.StepRecord{RunID: "run-1", Seq: 1, Step: "look", Kind: "parallel", Status: "ok", Output: `{"json":1}`, StartedAt: time.Now(), FinishedAt: time.Now()}))
	did, err := readWork(ctx, db, "run-1")
	c.check(err)
	if got := readSigns(did).words; !slices.Equal(got, []string{"1 finding"}) {
		t.Error(got)
	}
	lines, err := evidence(ctx, db, "run-1")
	c.check(err)
	top, _, _ := strings.Cut(strings.Join(lines, "\n"), "Steps")
	contains(t, top, "Reviews", "b0 ada · needs-attention · 2 findings", "b1 bob · incomplete", "high · candidate · share.sh · Loses a cent", "mola finding show")
	if all := strings.Join(lines, "\n"); strings.Contains(all, `{"json"`) {
		t.Error(all)
	}
}

// A ticket whose run was asked to stop says so, and s has nothing more to do.
func TestStoppingOnWork(t *testing.T) {
	c := newConsole(t)
	tk := c.create("api", ticketdb.New{Title: "One", Type: "task"})
	ctx, db := t.Context(), c.m.eng.Store
	c.check(db.CreateRun(ctx, &store.Run{ID: "run-1", Flow: "fix", Event: "{}", Status: store.StatusRunning, StartedAt: time.Now()}))
	c.check(db.StartStep(ctx, "run-1", 1, "s", "shell", 1, time.Now()))
	c.claim("api", tk.ID, "run-1")
	c.m.tab = tabWork
	c.refresh()
	c.choose("running")
	c.decide("s")
	c.refresh()
	c.choose("stopping")
	c.press("s")
	if c.m.confirm != nil || !strings.Contains(c.m.message, "asked to already") {
		t.Errorf("s said %q", c.m.message)
	}
	contains(t, strings.Join(c.m.rows()[c.m.pos].text, "\n"), "stopping: run run-1 was asked to stop")
}

// A project without a database reads mola.yaml each time, so it recovers from
// one that was saved half-written, with what the file says now.
func TestBrokenProjectWithoutADatabaseRecovers(t *testing.T) {
	c := newConsole(t)
	c.m.tab = tabWork
	c.refresh()
	c.write("web/mola.yaml", "routes: [")
	contains(t, c.refresh(), "project does not load")
	c.write("web/mola.yaml", "tickets: {prefix: w}\nroutes: [{match: {type: [bug]}, flow: fix}]")
	c.create("web", ticketdb.New{Title: "One", Type: "task"})
	got := c.refresh()
	contains(t, got, "web   ·   1 ticket", "unrouted")
	if strings.Contains(got, "does not load") {
		t.Error(got)
	}
	eng, _ := c.m.sites[1].engine()
	c.refresh()
	if again, _ := c.m.sites[1].engine(); again != eng {
		t.Error("the project is opened again on every refresh")
	}
}

// A run can succeed with findings, or with a review that is incomplete. Every
// place that asks for its work to be accepted says so.
func TestAcceptingSaysWhatTheReviewLeft(t *testing.T) {
	c := newConsole(t)
	c.m.width = 80
	tk := c.create("api", ticketdb.New{Title: "Reviewed", Type: "task"})
	c.refresh()
	eng, ctx := c.m.eng, t.Context()
	c.check(eng.Store.CreateRun(ctx, &store.Run{ID: "run-1", Flow: "fix", Event: "{}", Status: store.StatusRunning, StartedAt: time.Now()}))
	c.claim("api", tk.ID, "run-1")
	call := store.Invocation{RunID: "run-1", Seq: 1, Branch: 1, Step: "s", Agent: "bob", Harness: "echo", Outcome: "incomplete"}
	c.check(eng.Store.StartInvocation(ctx, call))
	c.check(eng.Store.EndInvocation(ctx, call))
	_, err := eng.Store.AddReports(ctx, "run-1", 1, "s", []store.Report{{Agent: "ada", Complete: true, Verdict: "needs-attention",
		Findings: []store.Finding{{Severity: "high", Title: "Loses a cent", File: "a.go", Status: store.FindingCandidate}}}, {Branch: 1, Agent: "bob", Detail: "timed out"}})
	c.check(err)
	fin := time.Now()
	c.check(eng.Store.FinishRun(ctx, &store.Run{ID: "run-1", Status: store.StatusSucceeded, FinishedAt: &fin}))
	const left = "run-1 finished (incomplete, 1 finding)"
	for _, tab := range []int{tabAttention, tabWork} {
		c.m.tab = tab
		c.refresh()
		c.choose(tk.ID)
		contains(t, c.text(), left+"; check its work")
		c.ask("c")
		contains(t, c.text(), "Run "+left+". Accept its work and close "+tk.ID+"?")
		c.press("esc")
		c.press("*")
		c.ask("c")
		contains(t, c.text(), "accept run run-1 (incomplete, 1 finding) and close")
		c.press("esc")
		c.press("esc")
	}
	rows, err := operator{p: eng.Project}.work(t.Context())
	c.check(err)
	contains(t, operator{p: eng.Project}.held(rows[tk.ID], ""), left+"; check it with mola show")
}

// What a row can't say in one line continues below it while there is room, and a
// line break in it is not a hidden character.
func TestDetailUsesFreeLines(t *testing.T) {
	c := newConsole(t)
	tk := c.create("api", ticketdb.New{Title: "Hooked", Type: "task"})
	c.refresh()
	c.claim("api", tk.ID, "run-1")
	eng := c.m.eng
	c.finish(eng.Store, "run-1", tk.ID+"@2", `{"issue":"`+tk.ID+`"}`, store.StatusFailed, "step build: after hook acceptance refused the result: src/count.sh\na BUG marker is left")
	c.m.width = 60
	text := func() string { return strings.Join(strings.Fields(c.refresh()), " ") }
	contains(t, text(), "refused the result: src/count.sh a BUG marker is left")
	c.m.height = 7 // one row, and one line for the detail
	contains(t, text(), tk.ID)
	rows, err := operator{p: eng.Project}.work(t.Context())
	c.check(err)
	contains(t, operator{p: eng.Project}.held(rows[tk.ID], ""), "src/count.sh a BUG marker is left, see mola show run-1")

	c.write("web/mola.yaml", "agents: {gpt: {harness: codex}}")
	p, err := config.Load(filepath.Join(c.root, "web"))
	if err == nil {
		t.Fatal("codex needs no vendors?", p)
	}
	c.m.sites[1].eng, c.m.sites[1].err = nil, err
	c.m.width, c.m.height = 100, 24
	c.refresh()
	c.choose("broken")
	contains(t, strings.Join(strings.Fields(c.text()), " "), "add this line to mola.yaml: vendors: [anthropic, openai]")
}

// Until the tickets are read, a failed ticket is a bare run with other keys. The
// first reading must not wait for the next second to put that right.
func TestFirstBoardRebuildsTheRows(t *testing.T) {
	for _, order := range []string{"rows first", "board first"} {
		c := newConsole(t)
		tk := c.create("web", ticketdb.New{Title: "Broke", Type: "task"})
		for _, s := range c.m.sites {
			s.refresh()
		}
		c.ended("web", tk.ID, "run-1", store.StatusFailed, "error")
		rows := c.m.load()()
		if order == "rows first" {
			c.update(rows)
			c.m.loading = false
		}
		cmd := c.update(loadBoard(t.Context(), c.m.sites))
		if order == "board first" {
			cmd = c.update(rows)
		}
		if cmd == nil {
			t.Fatal(order, "reads nothing")
		}
		s, ok := cmd().(snapshot)
		if !ok {
			t.Fatalf("%s: waits for the next tick", order)
		}
		c.update(s)
		c.choose(tk.ID)
		c.ask("r")
		contains(t, c.text(), "Release "+tk.ID+"?")
	}
}
