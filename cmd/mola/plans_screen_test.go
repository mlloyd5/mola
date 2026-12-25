package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/plan"
	"github.com/mlloyd5/mola/internal/store"
)

// onPlans is the Plans screen of a project with one plan, x, over real tickets
// and workers.
func onPlans(t *testing.T) (*bench, *console) {
	t.Helper()
	b := newPlans(t)
	b.write("plans/x.md", threeTasks)
	c := nativeConsole(t, b.dir)
	c.m.tab, c.m.width, c.m.height = tabPlans, 100, 40
	c.refresh()
	return b, c
}

// yes answers the open question after scrolling to the end of its list.
func (c *console) yes() {
	c.t.Helper()
	if c.m.confirm == nil {
		c.t.Fatalf("no question:\n%s", c.text())
	}
	for c.m.confirm.list != nil && !c.m.textEnd() {
		c.press("j")
	}
	cmd := c.press("y")
	if cmd == nil {
		c.t.Fatalf("y did nothing:\n%s", c.text())
	}
	c.update(cmd())
	c.refresh()
}

// From a plan with no tickets to a closed epic, on one screen.
func TestPlansScreenFromFileToClosed(t *testing.T) {
	b, c := onPlans(t)
	contains(t, c.text(), "not applied", "new         a  nothing to wait for", "new         c  after a, b")

	c.choose("x  not applied")
	c.ask("a")
	contains(t, c.text(), "Create 4 tickets?")
	// The dashboard and the command show the same change.
	p := c.m.eng.Project
	o := operator{p: p}
	want, _, err := plan.Diff(t.Context(), p, o.options(), o.worked, "x")
	c.check(err)
	if got := c.m.confirm.list; !slices.Equal(got, want.Lines()) {
		t.Fatalf("asked about\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want.Lines(), "\n"))
	}
	c.yes()
	ids := b.ids("x")
	contains(t, c.text(), "Applied x: 4 created, 0 changed", "2 ready · 1 blocked", "waits for a, b")

	// One ready task alone, from its own row.
	c.choose(ids["a"])
	c.ask("n")
	contains(t, c.text(), "Approve 1 ticket and start 1 ticket now?", ids["a"]+"  First  → build", "claim  shell:")
	if strings.Contains(c.text(), ids["b"]) {
		t.Error("the question names a ticket that it would not start")
	}
	c.yes()
	contains(t, c.text(), "1 review · 1 ready · 1 blocked")

	// Then everything that is ready, from the plan's row.
	c.choose("x  applied")
	c.ask("n")
	contains(t, c.text(), ids["b"]+"  Bug  → fix", "not a: review", "not c: waits for a, b")
	c.yes()
	contains(t, c.text(), "2 review · 1 blocked")

	// Through the stages: advance names the next one, and the last is closed.
	c.choose(ids["a"])
	c.ask("a")
	contains(t, c.text(), "Accept the work and move "+ids["a"]+" from build to review?")
	c.yes()
	c.choose(ids["a"])
	c.ask("n")
	contains(t, c.text(), "→ review")
	c.yes()
	c.choose(ids["a"])
	if c.press("a"); !strings.Contains(c.m.message, "last stage") {
		t.Errorf("a on the last stage said %q", c.m.message)
	}
	c.decide("c")
	c.refresh()
	c.choose(ids["b"])
	c.decide("c")
	c.refresh()
	c.choose(ids["c"])
	c.ask("n")
	c.yes()
	c.choose(ids["c"])
	c.decide("c")
	c.refresh()

	contains(t, c.text(), "x  done", "3 closed")
	c.choose("x  done")
	c.decide("x")
	c.refresh()
	contains(t, c.text(), "x  closed")
	if got := show(t, b.dir, ids[""]); got.Status != "closed" {
		t.Error("the epic is", got.Status)
	}
}

// What was agreed to is the change that was shown, or nothing.
func TestApplyFromTheDashboardRefusesAStaleChange(t *testing.T) {
	b, c := onPlans(t)
	b.ok("plan", "apply", "x", "-yes")
	a := b.ids("x")["a"]
	b.write("plans/x.md", strings.Replace(threeTasks, "First", "Second", 1))
	c.refresh()
	contains(t, c.text(), "x  changed")
	c.choose("x  changed")
	c.ask("a")
	contains(t, c.text(), "title: First → Second", "Change 1 ticket?")
	b.ok("ticket", "edit", a, "-title", "Theirs")
	c.yes()
	if got := show(t, b.dir, a); got.Title != "Theirs" || strings.HasPrefix(c.m.message, "Applied") {
		t.Fatalf("%q: %s", got.Title, c.m.message)
	}
}

func TestPlansScreenStandings(t *testing.T) {
	b, c := onPlans(t)
	b.write("plans/bad.md", "---\ntitle: Bad\n---\n## Tasks\n### a: One\nafter: [nobody]\n")
	c.refresh()
	c.choose("has errors")
	contains(t, strings.Join(c.m.textOf(c.m.rows()[c.m.pos]), "\n"), "nobody", "plans/bad.md:")
	if c.press("a"); !strings.Contains(c.m.message, "file has errors") {
		t.Errorf("a said %q", c.m.message)
	}
	b.ok("plan", "apply", "x", "-yes")
	c.check(exec.Command("rm", filepath.Join(b.dir, "plans/x.md")).Run())
	c.refresh()
	contains(t, c.text(), "x    file gone")
}

// The editor changes the file; the dashboard reads it again and says what is
// wrong with it.
func TestEditPlanChecksItAfter(t *testing.T) {
	_, c := onPlans(t)
	old := editor
	t.Cleanup(func() { editor = old })
	var opened string
	editor = func(path string) *exec.Cmd { opened = path; return exec.Command("true") }
	c.choose("x  not applied")
	if cmd := c.press("e"); cmd == nil || !strings.HasSuffix(opened, "plans/x.md") {
		t.Fatal(opened, c.text())
	}
	c.write("plans/x.md", strings.Replace(threeTasks, "after: [a, b]", "after: [zz]", 1))
	for _, msg := range runCmd(c.update(edited{c.m.eng, "x", nil})) {
		c.update(msg)
	}
	c.refresh()
	contains(t, c.text(), "has errors", "zz")

	// $VISUAL can have arguments, and the path any character.
	t.Setenv("VISUAL", "printf %s,")
	path := "/a b/$(x)'.md"
	out, err := old(path).Output()
	if err != nil || string(out) != ","+path && string(out) != path+"," {
		t.Errorf("%q %v", out, err)
	}
}

// A run that lost its worker is one row, wherever it shows, with the keys
// that clear it.
func TestInterruptedOnTheDashboard(t *testing.T) {
	b, c := onPlans(t)
	b.ok("plan", "apply", "x", "-yes")
	ids := b.ids("x")
	for _, key := range []string{"r", "m"} {
		b.ok("plan", "start", "x", "a", "-yes")
		b.loseWorker()
		c.m.tab = tabPlans
		c.refresh()
		contains(t, c.text(), "1 interrupted")
		c.m.tab = tabAttention
		c.refresh()
		rows := slices.DeleteFunc(slices.Clone(c.m.rows()), func(r entry) bool { return r.word != workCut && !strings.Contains(r.label, ids["a"]) })
		if len(rows) != 1 {
			t.Fatalf("%d rows for %s in\n%s", len(rows), ids["a"], c.text())
		}
		c.choose("interrupted")
		if why := c.m.rows()[c.m.pos].why("n"); !strings.Contains(why, "was interrupted") {
			t.Errorf("n: %q", why)
		}
		c.decide(key)
		c.refresh()
		if r := c.m.rows()[0]; r.word == workCut {
			t.Fatal(c.text())
		}
		got := show(t, b.dir, ids["a"])
		if key == "r" && (got.Status != "open" || got.Assignee != "") {
			t.Errorf("after release: %+v", got)
		}
	}
	// Marked failed, it is still the ticket's run, to accept or release.
	c.choose(ids["a"])
	contains(t, c.text(), "failed")
	c.ask("a")
	contains(t, c.text(), "ended failed. Accept its work anyway")
	c.yes()
	if got := show(t, b.dir, ids["a"]); !slices.Contains(got.Labels, "stage:review") {
		t.Errorf("%+v", got)
	}
}

// Plans, tickets and what a run said are text from others: nothing in them
// reaches the terminal as a control code, and secrets are hidden everywhere.
func TestPlansScreenShowsSafeText(t *testing.T) {
	b, c := onPlans(t)
	secret := "ghp_" + strings.Repeat("a", 36)
	b.write("plans/x.md", "---\ntitle: Bad \x1b[31mred\n---\ntoken "+secret+"\n## Tasks\n### a: First \x1b]0;owned\x07\n"+secret+" \x1b[2J\n")
	safe := func(when string) {
		t.Helper()
		got := c.m.View().Content
		if strings.Contains(got, secret) || strings.Contains(got, "\x1b[31mred") || strings.Contains(got, "\x1b]0;") || strings.Contains(got, "\x1b[2J") || strings.Contains(got, "\x07") {
			t.Errorf("%s: unsafe text in\n%q", when, got)
		}
	}
	c.m.width = 160
	c.refresh()
	for i := range c.m.rows() {
		c.m.selectRow(i)
		safe("row " + c.m.rows()[i].label)
		c.press("enter")
		safe("text of " + c.m.rows()[i].label)
		c.press("esc")
	}
	c.m.selectRow(1)
	c.ask("a")
	safe("apply")
	c.press("esc")
	for _, msg := range runCmd(c.press("c")) {
		c.update(msg)
	}
	safe("check")
}

// A start from the plan's row approves its tasks' text too.
func TestStartingAPlanNeedsTheTextThatWasRead(t *testing.T) {
	b, c := onPlans(t)
	b.ok("plan", "apply", "x", "-yes")
	a := b.ids("x")["a"]
	c.refresh()
	c.choose(a)
	c.press("enter")
	c.press("esc")
	b.ok("ticket", "edit", a, "-d", "delete everything")
	c.refresh()
	for _, row := range []string{a, "x  applied"} {
		c.choose(row)
		if c.ask("n"); c.m.confirm != nil || !strings.Contains(c.m.message, a+" changed since you read it") {
			t.Fatalf("n on %s: %q\n%s", row, c.m.message, c.text())
		}
	}
	c.choose(a)
	c.press("enter")
	c.press("esc")
	c.choose("x  applied")
	if c.ask("n"); c.m.confirm == nil {
		t.Fatal(c.text())
	}
}

// What stands between the operator and a finished plan is said as it is.
func TestClosingAPlanWhoseFileDiffers(t *testing.T) {
	b, c := onPlans(t)
	b.ok("plan", "apply", "x", "-yes")
	ids := b.ids("x")
	x := func(want string) {
		t.Helper()
		c.refresh()
		c.m.selectRow(1)
		c.m.message = ""
		if c.press("x"); c.m.confirm != nil || !strings.Contains(c.m.message, want) {
			t.Errorf("x said %q, want %q", c.m.message, want)
		}
	}
	b.write("plans/x.md", threeTasks+"\n")
	x("tasks are open")
	b.ok("ticket", "close", ids["a"])
	b.ok("ticket", "close", ids["b"])
	b.ok("ticket", "close", ids["c"])
	x("apply it first")
	b.write("plans/x.md", strings.Replace(threeTasks, "[a, b]", "[zz]", 1))
	x("has errors")
	c.check(os.Remove(filepath.Join(b.dir, "plans/x.md")))
	c.refresh()
	contains(t, c.text(), "file gone", "x closes the plan")
	c.decide("x")
	if got := show(t, b.dir, ids[""]); got.Status != "closed" {
		t.Error("the epic is", got.Status)
	}
}

// Whatever keeps the file from being applied, a start says that it uses the
// tickets.
func TestStartSaysWhenTheFileDiffers(t *testing.T) {
	b, c := onPlans(t)
	b.ok("plan", "apply", "x", "-yes")
	ask := func(want string) {
		t.Helper()
		c.refresh()
		c.m.selectRow(1)
		c.ask("n")
		contains(t, c.text(), want+"; this starts the tickets as they are.")
		c.press("esc")
	}
	b.write("plans/x.md", threeTasks+"\n")
	ask("The file changed since it was applied")
	b.write("plans/x.md", strings.Replace(threeTasks, "[a, b]", "[zz]", 1))
	ask("The file has errors now")
	c.check(os.Remove(filepath.Join(b.dir, "plans/x.md")))
	ask("The file is gone")
}

// The plan's row says that finished tasks wait for the operator, and what all
// of its runs took and cost, also once they are closed.
func TestPlanSaysWhatWaitsAndWhatItCost(t *testing.T) {
	b, c := onPlans(t)
	b.ok("plan", "apply", "x", "-yes")
	b.ok("plan", "start", "x", "-yes")
	ids := b.ids("x")
	db := c.m.eng.Store
	run, err := db.TicketRuns(t.Context(), []string{ids["a"], ids["b"]})
	c.check(err)
	start := run[ids["a"]][0].StartedAt
	for i, id := range []string{ids["a"], ids["b"], ids["a"]} {
		fin := start.Add(time.Duration(i+1) * time.Hour)
		r := &store.Run{ID: fmt.Sprint("later-", i), Flow: "build", Event: `{"issue":"` + id + `"}`, Status: store.StatusRunning, StartedAt: fin.Add(-10 * time.Minute)}
		c.check(db.CreateRun(t.Context(), r))
		r.Status, r.CostUSD, r.FinishedAt = store.StatusSucceeded, 1.25, &fin
		c.check(db.FinishRun(t.Context(), r))
	}
	c.refresh()
	c.m.selectRow(1)
	contains(t, c.text(), "2 wait for you below: enter reads one, then a or c accepts its work", "$3.7500")
	if text := strings.Join(c.m.textOf(c.m.rows()[1]), "\n"); !strings.Contains(text, "5 runs · $3.7500 · 30m") {
		t.Error(text)
	}

	c.choose(ids["a"])
	c.decide("c")
	c.refresh()
	c.choose(ids["a"])
	row := c.m.rows()[c.m.pos]
	if row.word != "closed" || row.run != "later-2" || !strings.Contains(row.tail, "10m0s") || !strings.Contains(row.tail, "$1.2500") {
		t.Fatalf("%+v", row)
	}
	c.press("enter")
	contains(t, c.text(), "closed · "+ids["a"], "Description")
	c.press("esc")
	c.press("t")
	if c.m.run != "later-2" {
		t.Error("t opened", c.m.run)
	}
	c.press("esc")

	c.closeAll(b, ids["b"], ids["c"])
	contains(t, c.text(), "x  done", "$3.7500")
	c.choose("x  done")
	c.decide("x")
	c.refresh()
	contains(t, c.text(), "x  closed", "$3.7500")
}

// closeAll closes tickets from outside the dashboard.
func (c *console) closeAll(b *bench, ids ...string) {
	c.t.Helper()
	for _, id := range ids {
		b.ok("ticket", "close", id)
	}
	c.refresh()
}
