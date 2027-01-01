package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// mark chooses each row and presses space on it.
func (c *console) mark(labels ...string) {
	c.t.Helper()
	for _, l := range labels {
		c.choose(l)
		c.space()
	}
}

func (c *console) marks(want int) {
	c.t.Helper()
	if got := c.m.markCount(); got != want {
		c.t.Fatalf("%d marked, want %d:\n%s", got, want, c.text())
	}
}

func (c *console) edit(project, id, text string) {
	c.t.Helper()
	_, err := c.store(project).Edit(c.t.Context(), ticketdb.Operator, id, ticket.Guard{}, ticketdb.Edit{Description: &text})
	c.check(err)
}

func sorted(s ...string) []string { slices.Sort(s); return s }

func (c *console) approved(project, id string) bool {
	c.t.Helper()
	return strings.Contains(strings.Join(c.get(project, id).Labels, " "), "approved")
}

// interrupted leaves a delivery whose worker stopped without reporting back.
func (c *console) interrupted(id, runID string) {
	c.t.Helper()
	ctx, db := c.t.Context(), c.m.eng.Store
	c.check(db.Enqueue(ctx, "fix", "", "", []event.Event{{ID: id}}))
	claim, err := db.Claim(ctx, "fix")
	c.check(err)
	run := &store.Run{ID: runID, Flow: "fix", EventID: id, Event: "{}", Status: store.StatusRunning, StartedAt: time.Now()}
	c.check(db.StartRun(ctx, run, claim.Token))
	fin := time.Now()
	run.Status, run.Error, run.FinishedAt = store.StatusFailed, "timed out", &fin
	c.check(db.Finalize(ctx, run, nil, true, nil))
}

func onWork(t *testing.T, titles ...string) (*console, []ticketdb.Ticket) {
	t.Helper()
	c := newConsole(t)
	c.m.tab = tabWork
	var out []ticketdb.Ticket
	for _, title := range titles {
		out = append(out, c.create("web", ticketdb.New{Title: title, Type: "task"}))
	}
	c.refresh()
	return c, out
}

// Marks last for minutes and can be off screen, so a ticket edited meanwhile
// must not be approved or closed as if it had been seen.
func TestMarksDropWhenTheRowChanges(t *testing.T) {
	c, tk := onWork(t, "One", "Two", "Three")
	c.mark(tk[0].ID, tk[1].ID, tk[2].ID)
	c.edit("web", tk[0].ID, "delete everything")
	_, err := c.store("web").CloseTicket(t.Context(), ticketdb.Operator, tk[2].ID, ticket.Guard{}, false, "")
	c.check(err)
	got := c.refresh()
	c.marks(1)
	if ids := sorted(tk[0].ID, tk[2].ID); !strings.Contains(got, "Changed, so unmarked: "+ids[0]+", "+ids[1]) || strings.Contains(got, "Nothing is marked") {
		t.Fatal(got)
	}
	c.decide("a")
	if c.approved("web", tk[0].ID) || !c.approved("web", tk[1].ID) {
		t.Fatal("approved the wrong ticket:", c.m.message)
	}

	// The text can stay the same while the flow picks the ticket up.
	c.refresh()
	c.mark(tk[1].ID)
	src := c.store("web").Source()
	now := c.get("web", tk[1].ID).Common()
	eng, err := c.m.sites[1].engine()
	c.check(err)
	c.check(eng.Store.Enqueue(t.Context(), "fix", "", "", []event.Event{now.Event(src.EventID(now), ticket.Decision{})}))
	if got := c.refresh(); !strings.Contains(got, "Changed, so unmarked: "+tk[1].ID+". Nothing is marked now") {
		t.Fatal(got)
	}
	c.marks(0)
}

// A delivery keeps its number when it is retried. If the retry is interrupted
// as well, that is another worker to check.
func TestMarkDropsWhenRetryIsInterrupted(t *testing.T) {
	c := newConsole(t)
	c.interrupted("e1", "run-one")
	c.refresh()
	c.mark("#1")
	c.check(c.m.eng.Store.Resolve(t.Context(), 1, "retry"))
	c.interrupted("e1", "run-two")
	if got := c.refresh(); !strings.Contains(got, "Changed, so unmarked: #1.") {
		t.Fatal(got)
	}
	c.marks(0)
}

// A change after the question opened is refused for that ticket alone, which
// stays marked until the next reading shows the change.
func TestBatchRefusesATicketThatJustChanged(t *testing.T) {
	c, tk := onWork(t, "One", "Two")
	c.mark(tk[0].ID, tk[1].ID)
	c.press("a")
	c.edit("web", tk[0].ID, "delete everything")
	c.update(c.press("y")())
	if c.approved("web", tk[0].ID) || !c.approved("web", tk[1].ID) {
		t.Fatal("approved the wrong ticket:", c.m.message)
	}
	want := "Approve: 1 done, 1 failed. First: " + tk[0].ID + " changed since you read it"
	if !strings.Contains(c.m.message, want) || len(c.m.marked) != 1 {
		t.Fatal(c.m.message, c.m.marked)
	}
	// The result stays readable when the change arrives, and doesn't claim
	// that the row is still marked.
	got := strings.Join(strings.Fields(c.refresh()), " ")
	if c.marks(0); !strings.Contains(got, "Changed, so unmarked: "+tk[0].ID) || !strings.Contains(got, " · "+want) || strings.Contains(got, "still marked") {
		t.Fatal(got)
	}
}

// Space moves the cursor on, so without the mark a second try would act on
// the row below the one that failed.
func TestOneMarkThatFailsIsMarkedAgain(t *testing.T) {
	c, tk := onWork(t, "One", "Two")
	c.mark(tk[0].ID)
	c.press("a")
	c.edit("web", tk[0].ID, "delete everything")
	c.update(c.press("y")())
	if !strings.Contains(c.m.message, tk[0].ID+" changed since you read it") || len(c.m.marked) != 1 {
		t.Fatal(c.m.message, c.m.marked)
	}
	c.refresh()
	if c.press("a"); c.m.confirm != nil || c.approved("web", tk[1].ID) {
		t.Fatal("asked about another row:", c.text())
	}

	// A flow that can't start is the same.
	c = newConsole(t)
	fakeLaunch(t, func(*config.Project, []string) *worker { return nil })
	c.m.tab = tabFlows
	c.refresh()
	c.choose("fix")
	c.space()
	if c.update(c.decideBatch("n")()); len(c.m.marked) != 1 {
		t.Fatal(c.m.message, c.m.marked)
	}
}

// A short screen has one line for a decision's result and the marks that were
// dropped after it. The result is shown nowhere else.
func TestShortScreenKeepsTheResult(t *testing.T) {
	c, tk := onWork(t, "One", "Two")
	c.update(tea.WindowSizeMsg{Width: 90, Height: 11})
	c.mark(tk[0].ID, tk[1].ID)
	c.press("a")
	for c.m.confirm != nil && !c.m.textEnd() {
		c.press("j")
	}
	c.edit("web", tk[0].ID, "delete everything")
	c.update(c.press("y")())
	if got := c.refresh(); !strings.Contains(got, "Approve: 1 done, 1 failed. First: "+tk[0].ID) {
		t.Fatal(got)
	}
}

// A result that arrives after another list was opened marks nothing there.
func TestFailuresAreMarkedOnTheirOwnList(t *testing.T) {
	c, tk := onWork(t, "One", "Two")
	c.mark(tk[0].ID, tk[1].ID)
	c.press("a")
	c.edit("web", tk[0].ID, "delete everything")
	cmd := c.press("y")
	c.press("1")
	c.update(cmd())
	if len(c.m.marked) != 0 || !strings.HasPrefix(c.m.message, "Approve: 1 done, 1 failed. First: ") {
		t.Fatal(c.m.marked, c.m.message)
	}
}

// Another project can have a flow, and so a row, of the same name.
func TestFailuresAreMarkedInTheirOwnProject(t *testing.T) {
	c := newConsole(t)
	for _, p := range []string{"api", "web"} {
		c.write(p+"/flows/other.yaml", "trigger: {type: script, command: 'true'}\nsteps:\n  s: {shell: 'true'}\n")
	}
	c.m.eng.Project, _ = config.Load(filepath.Join(c.root, "api"))
	fakeLaunch(t, func(*config.Project, []string) *worker { return nil })
	c.m.tab = tabFlows
	c.refresh()
	c.press("*")
	c.marks(2)
	cmd := c.decideBatch("n")
	c.press("o")
	c.refresh()
	if c.update(cmd()); c.m.project() != "web" || len(c.m.marked) != 0 || !strings.HasPrefix(c.m.message, "2 failed. ") {
		t.Fatal(c.m.project(), c.m.marked, c.m.message)
	}
}

// Only the last few names fit, so the latest come first, and the notice goes
// when the marks do.
func TestDroppedMarksAreCounted(t *testing.T) {
	var titles []string
	for i := range 10 {
		titles = append(titles, fmt.Sprintf("Idea %d", i))
	}
	c, tk := onWork(t, titles...)
	c.press("*")
	for _, x := range tk[:9] {
		c.edit("web", x.ID, "delete everything")
		if got := c.refresh(); !strings.Contains(got, "Changed, so unmarked: "+x.ID) {
			t.Fatal(got)
		}
	}
	if got := c.text(); !strings.Contains(got, tk[5].ID+" and 5 more") {
		t.Fatal(got)
	}
	// Marked again, a row isn't one that was unmarked.
	c.mark(tk[8].ID)
	if got := c.text(); !strings.Contains(got, "unmarked: "+tk[7].ID) || !strings.Contains(got, " and 4 more") {
		t.Fatal(got)
	}
	if c.press("esc"); c.m.marked != nil || strings.Contains(c.text(), "unmarked") {
		t.Fatal(c.text())
	}
}

// A key pressed for marks that a refresh has just dropped must not act on the
// row under the cursor, which nobody chose.
func TestKeyAfterTheLastMarkIsDropped(t *testing.T) {
	c, tk := onWork(t, "One", "Two")
	for name, choose := range map[string]func(){
		"move":  func() { c.press("k") },
		"read":  func() { c.press("enter"); c.press("esc") },
		"esc":   func() { c.press("esc") },
		"space": func() { c.space() },
	} {
		c.mark(tk[0].ID)
		c.edit("web", tk[0].ID, "delete everything before "+name)
		c.refresh()
		c.choose(tk[1].ID)
		if c.press("a"); c.m.confirm != nil || !strings.Contains(c.text(), tk[0].ID+". Nothing is marked now; move or press esc") {
			t.Fatal(name, c.text())
		}
		choose()
		if c.press("a"); c.m.confirm == nil && name != "move" {
			t.Fatal(name, "did not choose a row:", c.text())
		}
		c.press("esc")
		c.press("esc")
		c.press("esc")
		if c.m.confirm != nil || c.m.marked != nil || c.m.message != "" || c.m.dropped != nil {
			t.Fatal(name, c.text())
		}
	}
}

// Looking at a run isn't leaving the list, and its rows aren't changes.
func TestMarksSurviveATimeline(t *testing.T) {
	c := newConsole(t)
	c.finish(c.m.eng.Store, "run-one", "manual:1", "{}", store.StatusFailed, "broke")
	c.finish(c.m.eng.Store, "run-two", "manual:2", "{}", store.StatusFailed, "broke")
	c.refresh()
	c.press("*")
	c.press("t")
	c.refresh()
	c.press("esc")
	c.refresh()
	c.marks(2)
}

// Quitting kills a decision that is under way, so q asks for another q.
func TestQuitWaitsForADecision(t *testing.T) {
	c, _ := onWork(t, "One", "Two")
	quits := func(cmd tea.Cmd) bool {
		if cmd == nil {
			return false
		}
		_, ok := cmd().(tea.QuitMsg)
		return ok
	}
	for _, key := range []tea.KeyPressMsg{{Code: 'q', Text: "q"}, {Code: 'c', Mod: tea.ModCtrl}} {
		c.press("*")
		done := c.decideBatch("a")
		if quits(c.update(key)) || !strings.Contains(c.text(), "Working: approve (2). Press q again to quit now, which can stop it part way") {
			t.Fatal(c.text())
		}
		if !quits(c.update(key)) {
			t.Fatal("the second key did not quit")
		}
		c.update(done())
		if !quits(c.update(key)) {
			t.Fatal("asked after the decision was done")
		}
		c.create("web", ticketdb.New{Title: "Three", Type: "task"})
		c.create("web", ticketdb.New{Title: "Four", Type: "task"})
		c.refresh()
	}
}

// Enter waits for the end of the list like y, and arrows scroll while typing.
func TestBatchCloseIsReadToTheEnd(t *testing.T) {
	var titles []string
	for i := range 30 {
		titles = append(titles, fmt.Sprintf("Idea %d", i))
	}
	c, _ := onWork(t, titles...)
	c.press("*")
	c.press("x")
	c.typeText("jk")
	for !c.m.textEnd() {
		if c.press("enter") != nil || c.m.confirm == nil || !strings.Contains(c.text(), "read the rest, then enter") {
			t.Fatal("enter worked before the list was read:", c.text())
		}
		c.update(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	if got := c.text(); !strings.Contains(got, "reason, optional: jk█") {
		t.Fatal(got)
	}
	c.update(c.press("enter")())
	if c.m.message != "Close: 30 done" {
		t.Fatal(c.m.message)
	}
}

// Marking a ticket doesn't replace reading it again.
func TestBatchNeedsTheTextThatWasRead(t *testing.T) {
	c, tk := onWork(t, "One", "Two")
	c.choose(tk[0].ID)
	c.press("enter")
	c.press("esc")
	c.edit("web", tk[0].ID, "delete everything")
	c.refresh()
	c.mark(tk[0].ID, tk[1].ID)
	if c.press("a"); c.m.confirm != nil || !strings.Contains(c.m.message, tk[0].ID+" changed since you read it") {
		t.Fatal(c.text())
	}
	c.marks(2)
	c.choose(tk[0].ID)
	c.press("enter")
	c.press("esc")
	if c.press("a"); c.m.confirm == nil {
		t.Fatal(c.text())
	}
}

// The question for a batch lists every ticket with what will happen to it
// and where it will run, and y waits for the end of the list.
func TestBatchListsEveryTicketAndItsFlow(t *testing.T) {
	c := newConsole(t)
	c.write("web/mola.yaml", "tickets: {prefix: w}\nroutes: [{match: {type: bug}, flow: fix}, {match: {type: task}, flow: deploy}]")
	c.write("web/flows/deploy.yaml", "trigger: {type: ticket}\nlimits: {objective_fields: [issue], max_objective_runs: 5}\nsteps:\n  s: {shell: 'true'}\n")
	want := map[string]string{}
	for i := range 30 {
		typ, flow := "bug", "fix"
		if i%3 == 0 {
			typ, flow = "task", "deploy"
		}
		title := fmt.Sprintf("Ticket number %d", i)
		tk := c.create("web", ticketdb.New{Title: title, Type: typ})
		want[tk.ID] = tk.ID + "  approve to run " + flow + " in web  ·  " + title
	}
	tk := c.create("api", ticketdb.New{Title: "Elsewhere", Type: "bug"})
	want[tk.ID] = tk.ID + "  approve to run fix in api  ·  Elsewhere"
	c.m.tab = tabWork
	c.refresh()
	c.press("*")
	c.marks(31)
	c.press("a")
	seen := c.text()
	if !strings.Contains(seen, "Approve 31 marked, as listed above?") || !strings.Contains(seen, "1 to run fix in api, ") ||
		!strings.Contains(seen, "20 to run fix in web") || !strings.Contains(seen, "10 to run deploy in web") {
		t.Fatal(seen)
	}
	if c.press("y") != nil || c.m.confirm == nil {
		t.Fatal("y ran before the list was read")
	}
	for !c.m.textEnd() {
		c.press("j")
		seen += c.text()
	}
	for id, line := range want {
		if !strings.Contains(seen, line) {
			t.Errorf("%s was not listed as %q", id, line)
		}
	}
	c.update(c.press("y")())
	if c.m.message != "Approve: 31 done" || c.m.text != nil {
		t.Fatal(c.m.message)
	}
}

// Mola can't tell whether an old worker has stopped, so a batch must ask too.
func TestBatchRetryAsksAboutWorkers(t *testing.T) {
	c := newConsole(t)
	c.interrupted("e1", "e1-run")
	c.interrupted("e2", "e2-run")
	c.refresh()
	c.press("r")
	if got := c.m.confirm.ask; got != "Worker stopped and effects checked? Run #1 again from the start?" {
		t.Fatal(got)
	}
	c.press("esc")
	c.press("*")
	for key, verb := range map[string]string{"r": "Retry", "a": "Ack"} {
		c.press(key)
		if got := c.m.confirm.ask; got != "Workers stopped and effects checked? "+verb+" 2 marked, as listed above?" {
			t.Fatal(got)
		}
		if got := c.text(); !strings.Contains(got, "#1  ") || !strings.Contains(got, "#2  ") || !strings.Contains(got, "fix in api") {
			t.Fatal(got)
		}
		c.press("esc")
	}
	if d, err := c.m.eng.Store.Delivery(t.Context(), "fix", "e1"); err != nil || d.State != "review" {
		t.Fatal(d, err)
	}
}

// Whether a stale run's worker has stopped is the operator's to check too.
func TestMarkFailedAsksAboutWorkers(t *testing.T) {
	c := newConsole(t)
	for _, id := range []string{"old-one", "old-two"} {
		old := time.Now().Add(-time.Hour)
		c.check(c.m.eng.Store.CreateRun(t.Context(), &store.Run{ID: id, Flow: "fix", EventID: "manual:" + id, Event: "{}", Status: store.StatusRunning, StartedAt: old}))
		c.check(c.m.eng.Store.StartStep(t.Context(), id, 1, "s", "shell", 1, old))
	}
	c.refresh()
	c.choose("old-one")
	c.press("m")
	if got := c.m.confirm.ask; got != "Worker stopped and effects checked? Mark manual run old-one failed?" {
		t.Fatal(got)
	}
	c.press("esc")
	c.press("*")
	c.press("m")
	if got := c.m.confirm.ask; got != "Workers stopped and effects checked? Mark failed 2 marked, as listed above?" {
		t.Fatal(got)
	}
}

// Delivery numbers are per project, and the cursor has left the marked row,
// so the question about a single mark is listed too.
func TestOneMarkIsNamed(t *testing.T) {
	c := newConsole(t)
	c.interrupted("e1", "api-run")
	home := c.m.eng
	web, err := config.Load(filepath.Join(c.root, "web"))
	c.check(err)
	db, err := store.Open(filepath.Join(web.Settings.StateDir, "mola.db"))
	c.check(err)
	c.m.sites[1].eng = &engine.Engine{Project: web, Store: db}
	c.m.eng = c.m.sites[1].eng
	c.interrupted("e1", "web-run")
	c.m.eng = home
	c.refresh()
	c.mark("#1")
	if c.m.pos != 1 {
		t.Fatal(c.text())
	}
	c.press("r")
	if got := c.text(); !strings.Contains(got, "Run #1 again from the start?") || !strings.Contains(got, "#1  run fix in api again from the start") {
		t.Fatal(got)
	}
	c.update(c.press("y")())
	if d, err := home.Store.Delivery(t.Context(), "fix", "e1"); err != nil || d.State == "review" {
		t.Fatal(d, err)
	}
	if d, err := db.Delivery(t.Context(), "fix", "e1"); err != nil || d.State != "review" {
		t.Fatal(d, err)
	}
}

// After any decision the marks are gone, so the next key can't reach rows
// left over from it, and one row still says which others it leaves alone.
func TestMarksClearAfterOneRow(t *testing.T) {
	c, tk := onWork(t, "One", "Two", "Three")
	c.mark(tk[1].ID)
	c.decide("a")
	c.marks(0)
	c.refresh()

	c.mark(tk[0].ID, tk[1].ID) // the second is approved already
	c.press("a")
	if got := c.m.confirm.ask; got != "Approve "+tk[0].ID+" to run fix? 1 other marked can't and is left alone." {
		t.Fatal(got)
	}
	c.update(c.press("y")())
	c.refresh()
	if c.m.marked != nil {
		t.Fatal(c.m.marked)
	}
	c.choose(tk[2].ID)
	if c.press("x"); !strings.HasPrefix(c.m.confirm.ask, "Close "+tk[2].ID+" ") {
		t.Fatal(c.m.confirm.ask)
	}
}

func TestMarksAreClearedByKeys(t *testing.T) {
	c, tk := onWork(t, "One", "Two")
	c.mark(tk[0].ID, tk[0].ID)
	c.marks(0)
	c.press("*")
	c.marks(2)
	c.press("*")
	c.marks(0)
	c.choose("web   ·")
	c.space()
	c.marks(2)
	c.choose("web   ·")
	c.space()
	c.marks(0)
	// A second * also unmarks a row that offers nothing, marked by hand.
	theirs := c.create("web", ticketdb.New{Title: "Started", Type: "task", Labels: []string{"approved"}})
	_, err := c.store("web").Claim(t.Context(), ticketdb.Actor{Run: "elsewhere"}, theirs.ID, "1")
	c.check(err)
	_, err = c.store("web").RemoveLabel(t.Context(), ticketdb.Operator, theirs.ID, "approved", ticket.Guard{})
	c.check(err)
	c.refresh()
	c.mark(theirs.ID)
	c.press("*")
	c.marks(3)
	c.press("*")
	c.marks(0)
	for name, press := range map[string]func(){
		"esc":    func() { c.press("esc") },
		"screen": func() { c.press("3"); c.press("2"); c.refresh() },
		"approval row": func() {
			c.press("1")
			c.refresh()
			c.m.marked = map[string]mark{"x": {}}
			c.choose("to approve")
			c.press("enter")
			c.refresh()
		},
	} {
		c.press("*")
		c.marks(2)
		press()
		if c.m.marked != nil {
			t.Fatal(name, "kept the marks")
		}
	}

	// Another project's flows aren't the ones that were marked.
	c.press("5")
	c.refresh()
	c.press("*")
	c.marks(1)
	if c.press("o"); c.m.project() != "web" || c.m.marked != nil {
		t.Fatal(c.m.project(), c.m.marked)
	}
}

// One key can be two decisions. The question, its list and the hints name both.
func TestMixedBatch(t *testing.T) {
	c := newConsole(t)
	db := c.m.eng.Store
	c.finish(db, "bad-run", "manual:1", "{}", store.StatusFailed, "tests broke")
	odd := c.create("api", ticketdb.New{Title: "Odd type", Type: "chore", Labels: []string{"approved"}})
	c.refresh()
	c.press("*")
	if got := c.text(); !strings.Contains(got, "2 marked: x dismiss/close  h hold") {
		t.Fatal(got)
	}
	c.press("x")
	if got := c.text(); !strings.Contains(got, "Dismiss 1 and close 1 marked, as listed above?") ||
		!strings.Contains(got, "bad-run  hide from this list") || !strings.Contains(got, odd.ID+"  close in api without doing it.  ·  Odd type") {
		t.Fatal(got)
	}
	c.typeText("wrong typo")
	c.update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	c.update(tea.PasteMsg{Content: "e,\nsee notes"})
	if got := c.text(); !strings.Contains(got, "reason, optional: wrong type, see notes█") {
		t.Fatal(got)
	}
	c.update(c.press("enter")())
	if got := c.refresh(); !strings.Contains(got, "Nothing needs you.") || c.get("api", odd.ID).Status != ticketdb.StatusClosed {
		t.Fatal(got)
	}
}

// Closing what several runs filed lists all of it.
func TestBatchCloseFiledListsEveryTicket(t *testing.T) {
	c := newConsole(t)
	ctx := t.Context()
	var filed []ticketdb.Ticket
	for _, run := range []string{"run-one", "run-two"} {
		bug := c.create("api", ticketdb.New{Title: "Bug for " + run, Type: "bug", Labels: []string{"approved"}})
		_, err := c.store("api").Claim(ctx, ticketdb.Actor{Run: run}, bug.ID, "1")
		c.check(err)
		c.finish(c.m.eng.Store, run, bug.ID+"@1", `{"issue":"`+bug.ID+`"}`, store.StatusSucceeded, "")
		for i := range 12 {
			tk, err := c.store("api").Create(ctx, ticketdb.Actor{Run: run}, ticketdb.New{Title: fmt.Sprintf("%s follow-up %d", run, i)})
			c.check(err)
			filed = append(filed, tk)
		}
	}
	c.refresh()
	c.mark("Bug for run-one", "Bug for run-two")
	c.press("f")
	if got := c.m.confirm.ask; got != "Close filed 2 marked, as listed above? Any claimed or edited since stay open." {
		t.Fatal(got)
	}
	if c.press("y") != nil || c.m.confirm == nil {
		t.Fatal("y ran before the list was read")
	}
	seen := c.text()
	for !c.m.textEnd() {
		c.press("j")
		seen += c.text()
	}
	for _, f := range filed {
		if !strings.Contains(seen, f.ID+"  "+f.Title) {
			t.Fatalf("%s was never on screen", f.Title)
		}
	}
	c.update(c.press("y")())
	for _, f := range filed {
		if got := c.get("api", f.ID); got.Status != ticketdb.StatusClosed {
			t.Fatal(got, c.m.message)
		}
	}
}

// A run that keeps a filed ticket isn't done: the result says which and why,
// for one run or several, and the row can be tried again.
func TestCloseFiledSaysWhatItKept(t *testing.T) {
	c := newConsole(t)
	bugs, filed := map[string]string{}, map[string][]ticketdb.Ticket{}
	for _, run := range []string{"run-one", "run-two"} {
		bug := c.create("api", ticketdb.New{Title: "Bug for " + run, Type: "bug", Labels: []string{"approved"}})
		bugs[run] = bug.ID
		_, err := c.store("api").Claim(t.Context(), ticketdb.Actor{Run: run}, bug.ID, "1")
		c.check(err)
		c.finish(c.m.eng.Store, run, bug.ID+"@1", `{"issue":"`+bug.ID+`"}`, store.StatusSucceeded, "")
		for i := range 2 {
			tk, err := c.store("api").Create(t.Context(), ticketdb.Actor{Run: run}, ticketdb.New{Title: fmt.Sprint("follow-up ", i)})
			c.check(err)
			filed[run] = append(filed[run], tk)
		}
	}
	c.refresh()
	c.mark("Bug for run-one", "Bug for run-two")
	c.press("f")
	kept := filed["run-one"][0]
	c.edit("api", kept.ID, "worth doing")
	c.update(c.press("y")())
	want := "Close filed: 1 done, 1 failed. First: " + bugs["run-one"] + ": closed 1 of the 2 tickets run run-one filed; kept " + kept.ID + ": "
	if !strings.HasPrefix(c.m.message, want) || c.get("api", kept.ID).Status != ticketdb.StatusOpen {
		t.Fatal(c.m.message)
	}
	c.refresh()
	if rows := c.m.markedRows(); len(rows) != 1 || rows[0].name() != bugs["run-one"] {
		t.Fatal(rows)
	}

	// Alone it says the same, and the next try has the text as it is now.
	c.press("esc")
	c.choose("Bug for run-one")
	c.press("f")
	if got := c.m.confirm.ask; got != "Close the 1 ticket listed above? Any claimed or edited since stay open." {
		t.Fatal(got)
	}
	c.edit("api", kept.ID, "worth doing soon")
	c.update(c.press("y")())
	if !strings.HasPrefix(c.m.message, "closed 0 of the 1 ticket run run-one filed; kept "+kept.ID) {
		t.Fatal(c.m.message)
	}
	c.refresh()
	c.update(c.decideBatch("f")())
	if c.m.message != "Closed 1 ticket run run-one filed" || c.get("api", kept.ID).Status != ticketdb.StatusClosed {
		t.Fatal(c.m.message)
	}
}

// A planning run's epic is often listed above its children, and a parent
// can't close before them. One decision still closes them all.
func TestBatchClosesParentsAfterChildren(t *testing.T) {
	c := newConsole(t)
	file := func(title, parent string) ticketdb.Ticket {
		t.Helper()
		n := ticketdb.New{Title: title, Type: "task"}
		if parent != "" {
			n.Links = []ticketdb.Link{{Kind: ticketdb.Parent, Other: parent}}
		}
		return c.create("web", n)
	}
	epic := file("Epic", "")
	story := file("Story", epic.ID)
	file("Task one", story.ID)
	file("Task two", epic.ID)
	other := file("Other epic", "")
	started := file("Started", other.ID)
	_, err := c.store("web").Claim(t.Context(), ticketdb.Actor{Run: "elsewhere"}, started.ID, "1")
	if err == nil {
		t.Fatal("claimed without approval")
	}
	_, err = c.store("web").AddLabel(t.Context(), ticketdb.Operator, started.ID, "approved", ticket.Guard{})
	c.check(err)
	_, err = c.store("web").Claim(t.Context(), ticketdb.Actor{Run: "elsewhere"}, started.ID, "2")
	c.check(err)

	c.m.tab = tabWork
	c.refresh()
	c.choose("web   ·")
	c.space()
	c.press("x")
	items := c.m.confirm.items
	if len(items) != 5 {
		t.Fatal(c.text())
	}
	// IDs are random, so put parents first: the worst order.
	depth := []string{"Other epic", "Epic", "Story", "Task one", "Task two"}
	slices.SortFunc(items, func(a, b item) int { return slices.Index(depth, a.title) - slices.Index(depth, b.title) })
	c.update(c.press("enter")())
	if want := "Close: 4 done, 1 failed. First: " + other.ID; !strings.HasPrefix(c.m.message, want) {
		t.Fatal(c.m.message)
	}
	c.refresh()
	if rows := c.m.markedRows(); len(rows) != 1 || rows[0].name() != other.ID {
		t.Fatal(rows)
	}
	if got := c.get("web", epic.ID); got.Status != ticketdb.StatusClosed {
		t.Fatal(got)
	}
}

// Marking is hinted at before the general keys, which a narrow terminal
// cuts off.
func TestMarkHintFitsNarrowTerminal(t *testing.T) {
	c := newConsole(t)
	c.m.tab, c.m.width = tabWork, 80
	c.create("web", ticketdb.New{Title: "Ready", Type: "bug", Labels: []string{"approved"}})
	c.refresh()
	c.choose("Ready")
	if got := c.text(); !strings.Contains(got, " n start   h hold   x close   enter read   space/* mark  ") {
		t.Fatal(got)
	}
}

// A start that fails on the selected row marks nothing, or the next key would
// act on that row wherever the cursor has gone.
func TestFailedStartMarksNothing(t *testing.T) {
	b, c := onPlans(t)
	b.write("plans/z.md", threeTasks)
	b.ok("plan", "apply", "x", "-yes")
	b.ok("plan", "apply", "z", "-yes")
	fakeLaunch(t, func(*config.Project, []string) *worker { return nil })
	x := b.ids("x")
	for _, row := range []string{"x  applied", x["a"]} {
		c.refresh()
		c.choose(row)
		c.ask("n")
		c.yes()
		contains(t, c.m.message, "no room for a log")
		c.marks(0)
		if c.m.lost {
			t.Error("a mark that was never made is said to be dropped")
		}
		c.choose("z  applied")
		if c.ask("n"); c.m.confirm == nil || !strings.Contains(c.m.confirm.list[0], b.ids("z")["a"]) {
			t.Fatalf("n on z:\n%s", c.text())
		}
		c.press("esc")
	}
	// The ticket changes under the question.
	c.choose(x["b"])
	c.ask("n")
	b.ok("ticket", "edit", x["b"], "-title", "Other")
	c.yes()
	if c.marks(0); c.m.lost {
		t.Error(c.m.message)
	}
}

// Space on a heading marks the rows that can be seen under it and take a
// decision, and marks that a filter hides later are counted.
func TestSpaceOnAHeadingMarksWhatIsShown(t *testing.T) {
	b, c := onPlans(t)
	b.ok("plan", "apply", "x", "-yes")
	ids := b.ids("x")
	b.ok("ticket", "close", ids["a"])
	c.refresh()
	c.mark("x  applied")
	c.marks(2) // a is closed
	c.press("esc")

	c.press("/")
	c.typeText("last")
	c.press("enter")
	c.m.selectRow(1)
	c.space()
	c.marks(1)
	contains(t, c.text(), " 1 marked: ")
	c.press("/")
	c.update(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	c.typeText("bug")
	c.press("enter")
	contains(t, c.text(), "1 marked (1 hidden)")
	c.press("?")
	contains(t, c.text(), "1 of them hidden by the filter")
}
