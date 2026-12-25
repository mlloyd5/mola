package main

import (
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

const councilYAML = `agents: {a: {harness: vote}}
harnesses: {vote: {command: [sh, vote.sh]}}
tickets:
  prefix: mo
  council: {flow: triage, step: vote, fields: {effort: [easy, hard]}}
routes:
  - {match: {council: {effort: easy}}, flow: fix}
  - {match: {}, flow: plan}
`

const councilFlow = `trigger: {type: council}
limits: {objective_fields: [issue], max_objective_runs: 9}
steps:
  vote:
    parallel: {agent: a, prompt: judge, count: 3, select: vote, vote_fields: [effort], quorum: 2}
    else: done
`

// councilDir is a project whose three agents all answer what the file
// answer says.
func councilDir(t *testing.T) (dir string, answer func(string)) {
	t.Helper()
	ticketEnv(t)
	t.Setenv("MOLA_PROJECTS", filepath.Join(t.TempDir(), "projects.yaml"))
	dir = ticketProject(t, councilYAML)
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "flows"), 0o700); err != nil {
		t.Fatal(err)
	}
	const flow = "trigger: {type: ticket}\nlimits: {objective_fields: [issue], max_objective_runs: 3}\nsteps:\n  s: {shell: 'true'}\n"
	write("flows/triage.yaml", councilFlow)
	write("flows/fix.yaml", flow)
	write("flows/plan.yaml", flow)
	write("vote.sh", "cat >/dev/null\nif grep -q down answer; then echo 'rate limited' >&2; exit 1; fi\ncat answer\n")
	answer = func(v string) { write("answer", `{"effort": "`+v+`"}`) }
	answer("easy")
	return dir, answer
}

func TestTriageCommand(t *testing.T) {
	dir, answer := councilDir(t)
	cli := func(want string, args ...string) {
		t.Helper()
		if out, err := mola(t, "", append([]string{"-C", dir}, args...)...); err != nil || !strings.Contains(out, want) {
			t.Fatalf("%v: %q, %v; want %q", args, out, err, want)
		}
	}
	refused := func(want string, args ...string) {
		t.Helper()
		if _, err := mola(t, "", append([]string{"-C", dir}, args...)...); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%v: %v, want %q", args, err, want)
		}
	}
	id := ok(t, dir, "", "new", "a", "-label", "approved")
	cli("triaging", "route")
	if _, err := os.Stat(filepath.Join(dir, ".mola", "mola.db")); err == nil {
		t.Fatal("approving or looking created mola.db")
	}
	refused("use mola triage", "poll", "triage")
	answer("down")
	refused("no verdict on "+id, "triage")
	cli("council: no verdict yet: it gave no verdict in 1 try", "route", id)
	answer("easy")
	cli("judged 1 ticket\n", "triage")
	cli("council: effort easy", "route", id)

	// Approved before there was a route, so it has to be approved for it.
	cli("unapproved (fix)", "route")
	ok(t, dir, "", "label", id, "approved")
	cli("→ fix", "route")

	cli("already judged: effort easy", "triage", id)
	answer("hard")
	cli(id+": effort hard", "triage", "-force", id)
	cli("unapproved (plan)", "route")
	cli("approved to run fix, but now goes to plan", "route", id)
	refused("usage", "triage", "-force")
}

// A council reads tickets nobody approved. One that is talked into filing a
// ticket would be run on that one too, without end, and one that claims the
// ticket it judges takes it from the flow that should run it.
func TestCouncilRunsChangeNoTickets(t *testing.T) {
	dir, _ := councilDir(t)
	t.Setenv("MOLA_TEST_MAIN", "1")
	script := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "vote.sh"), []byte("cat >/dev/null\n"+body+"\ncat answer\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	triage := func(args ...string) {
		t.Helper()
		if out, err := mola(t, "", append([]string{"-C", dir, "triage"}, args...)...); err != nil {
			t.Fatal(out, err)
		}
	}
	refused := func(what string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, "log"))
		if err != nil || strings.Count(string(b), "the council can't "+what) != 3 {
			t.Fatalf("want three refusals to %s: %s, %v", what, b, err)
		}
		if err := os.Remove(filepath.Join(dir, "log")); err != nil {
			t.Fatal(err)
		}
	}
	// MOLA_FLOW is only what the environment says; the run's record decides.
	script(`MOLA_FLOW=fix "$MOLA_BIN" ticket new copy 2>>log`)
	id := ok(t, dir, "", "new", "a", "-type", "bug")
	triage()
	refused("file tickets")
	if l := decode[[]jsonTicket](t, ok(t, dir, "", "list", "-json")); len(l) != 1 {
		t.Fatal(l)
	}
	ok(t, dir, "", "label", id, "approved")

	claim := func() {
		t.Helper()
		script(`"$MOLA_BIN" ticket claim ` + id + ` -rev ` + show(t, dir, id).Revision + ` 2>>log`)
	}
	// Judged and approved already, so its state doesn't stop a claim.
	claim()
	triage("-force", id)
	refused("claim tickets")
	// An earlier rule routes it without the council.
	yaml := strings.Replace(councilYAML, "routes:\n", "routes:\n  - {match: {type: bug}, flow: fix}\n", 1)
	if err := os.WriteFile(filepath.Join(dir, "mola.yaml"), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	ok(t, dir, "", "edit", id, "-title", "b") // not judged yet
	claim()
	triage(id)
	refused("claim tickets")
	if got := show(t, dir, id); got.Status != "open" || got.Assignee != "" {
		t.Fatalf("%+v", got)
	}
	// The flow it goes to still can.
	flow := "trigger: {type: ticket}\nlimits: {objective_fields: [issue], max_objective_runs: 3}\nsteps:\n  s: {shell: '\"$MOLA_BIN\" ticket claim'}\n"
	if err := os.WriteFile(filepath.Join(dir, "flows/fix.yaml"), []byte(flow), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mola(t, "", "-C", dir, "poll", "fix"); err != nil {
		t.Fatal(err)
	}
	if got := show(t, dir, id); got.Status != "in_progress" {
		t.Fatalf("%+v", got)
	}
}

func TestDashboardShowsTheCouncil(t *testing.T) {
	dir, answer := councilDir(t)
	id := ok(t, dir, "", "new", "Judge me")
	c := nativeConsole(t, dir)
	c.m.tab = tabWork
	if got := c.refresh(); !strings.Contains(got, "triaging") || strings.Contains(got, "waiting  ") {
		t.Fatal(got)
	}
	// A council out of runs waits for the operator.
	answer("down")
	for range 3 {
		if _, err := mola(t, "", "-C", dir, "triage"); err == nil {
			t.Fatal("judged with its agents down")
		}
	}
	c.m.tab = tabAttention
	c.refresh()
	c.choose("council")
	if got := c.text(); !strings.Contains(got, "mola triage tries again") {
		t.Fatal(got)
	}

	answer("easy")
	if _, err := mola(t, "", "-C", dir, "triage"); err != nil {
		t.Fatal(err)
	}
	c.m.tab = tabWork
	if got := c.refresh(); !strings.Contains(got, "unapproved  → fix") {
		t.Fatal(got)
	}
	c.choose(id)
	// Judged again since the operator looked.
	answer("hard")
	if _, err := mola(t, "", "-C", dir, "triage", "-force", id); err != nil {
		t.Fatal(err)
	}
	c.decide("a")
	if !strings.Contains(c.m.message, "now goes to plan") || slices.Contains(show(t, dir, id).Labels, "approved") {
		t.Fatal(c.m.message)
	}
	c.refresh()
	c.choose(id)
	c.decide("a")
	if got := c.refresh(); !strings.Contains(got, "routed      → plan") {
		t.Fatal(got)
	}
}

// approvedFor is the flow a labelled ticket was approved for.
func approvedFor(t *testing.T, dir, id string) string {
	t.Helper()
	p, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ticketdb.OpenExisting(ticketdb.Path(p), ticketdb.OptionsFor(p))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tk, err := s.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(tk.Labels, "approved") {
		return "not approved"
	}
	return tk.ApprovedFlow
}

// Each approval in a batch is for the flow its line in the question names, and
// one that the council sends elsewhere while the question is open is refused.
func TestBatchApprovesTheFlowsInTheQuestion(t *testing.T) {
	dir, answer := councilDir(t)
	triage := func(args ...string) {
		t.Helper()
		if _, err := mola(t, "", append([]string{"-C", dir, "triage"}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	moved, easy, late := ok(t, dir, "", "new", "Moved"), ok(t, dir, "", "new", "Easy"), ok(t, dir, "", "new", "Late")
	triage()
	ok(t, dir, "", "label", moved, "approved")
	answer("hard")
	triage("-force", moved)
	fresh := ok(t, dir, "", "new", "Not judged")

	c := nativeConsole(t, dir)
	c.m.tab = tabWork
	c.refresh()
	c.choose(moved)
	c.press("a")
	if got := c.m.confirm.ask; got != "Approve "+moved+" to run plan instead of fix?" {
		t.Fatal(got)
	}
	c.press("esc")
	c.press("*")
	c.press("a")
	got := strings.Join(strings.Fields(c.text()), " ")
	for _, want := range []string{
		"2 to run fix in ", "1 to run plan in ",
		moved + " approve again, to run plan in ", ", instead of fix · Moved",
		easy + " approve to run fix in ", late + " approve to run fix in ",
		"Approve 3 marked, as listed above? 1 other marked can't and is left alone; 1 waits for the council.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in %s", want, got)
		}
	}
	if strings.Contains(got, fresh) {
		t.Error("listed a ticket it can't approve:", got)
	}
	triage("-force", late)
	c.update(c.press("y")())
	if want := "Approve: 2 done, 1 failed. First: " + late + " now goes to plan; check it again"; c.m.message != want {
		t.Fatal(c.m.message)
	}
	for id, want := range map[string]string{moved: "plan", easy: "fix", late: "not approved", fresh: "not approved"} {
		if got := approvedFor(t, dir, id); got != want {
			t.Errorf("%s approved for %q, want %q", id, got, want)
		}
	}
	// The new flow isn't the one that was marked.
	if got := c.refresh(); !strings.Contains(got, "Changed, so unmarked: "+late) {
		t.Fatal(got)
	}
	c.marks(0)
}

// A verdict changes what a decision would do to the ticket, so it drops the
// mark, and a ticket that is still waiting for one can be closed.
func TestMarksOnTriagingTickets(t *testing.T) {
	dir, _ := councilDir(t)
	first, second := ok(t, dir, "", "new", "First"), ok(t, dir, "", "new", "Second")
	c := nativeConsole(t, dir)
	c.m.tab = tabWork
	c.refresh()
	c.mark(first, second)
	c.press("a")
	if c.m.confirm != nil {
		t.Fatal(c.text())
	}
	if _, err := mola(t, "", "-C", dir, "triage", first); err != nil {
		t.Fatal(err)
	}
	if got := c.refresh(); !strings.Contains(got, "Changed, so unmarked: "+first) {
		t.Fatal(got)
	}
	c.marks(1)
	// Another ticket can be approved now, so there is something to explain.
	if c.press("a"); c.m.message != "None of the 1 marked can approve; 1 waits for the council" {
		t.Fatal(c.m.message)
	}
	c.press("x")
	c.update(c.press("enter")())
	if got := show(t, dir, second); got.Status != "closed" {
		t.Fatal(got.Status, c.m.message)
	}
	if out, err := mola(t, "", "-C", dir, "triage"); err != nil || out != "judged 0 tickets\n" {
		t.Fatal(out, err)
	}
}

// The dashboard shows only the last line of a sweep, so it has to say what was
// judged as well as what wasn't.
func TestTriageCountsWhatItJudged(t *testing.T) {
	dir, answer := councilDir(t)
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("flows/triage.yaml", strings.Replace(councilFlow, "prompt: judge", "prompt: 'judge {{ .Event.title }}'", 1))
	write("vote.sh", "if grep -q Refuse || grep -q down answer; then echo 'policy refusal' >&2; exit 1; fi\ncat answer\n")
	last := func() string {
		t.Helper()
		_, err := mola(t, "", "-C", dir, "triage")
		if err == nil {
			t.Fatal("no failure")
		}
		lines := strings.Split(err.Error(), "\n")
		return lines[len(lines)-1]
	}
	ok(t, dir, "", "new", "One")
	bad := ok(t, dir, "", "new", "Refuse")
	ok(t, dir, "", "new", "Two")
	if got := last(); !strings.HasPrefix(got, "judged 2 tickets; the council gave no verdict on "+bad+": ") || !strings.Contains(got, "policy refusal") {
		t.Fatal(got)
	}

	// Two with no answer in a row end the sweep.
	answer("down")
	for range 3 {
		ok(t, dir, "", "new", "More")
	}
	_, err := mola(t, "", "-C", dir, "triage")
	if err == nil || strings.Count(err.Error(), "\nthe council gave no verdict on ") != 1 || !strings.Contains(err.Error(), "stopped with 2 more waiting\n") {
		t.Fatal("want every failure listed:", err)
	}
	if got := last(); !strings.HasPrefix(got, "judged 0 tickets; no verdict on 2, 2 not tried. First: the council gave no verdict on ") || !strings.Contains(got, "policy refusal") {
		t.Fatal(got)
	}
}

// A ticket the council gave no verdict on needs the operator once Mola stops
// trying, and then once, not once for each run.
func TestAttentionShowsCouncilFailuresOnce(t *testing.T) {
	dir, answer := councilDir(t)
	id := ok(t, dir, "", "new", "Judge me")
	c := nativeConsole(t, dir)
	kinds := func(want ...string) {
		t.Helper()
		c.refresh()
		var got []string
		for _, r := range c.m.screen.rows {
			got = append(got, strings.Fields(r.label)[0])
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v\n%s", got, want, c.text())
		}
	}
	fail := func(args ...string) {
		t.Helper()
		answer("down")
		if _, err := mola(t, "", append([]string{"-C", dir, "triage"}, args...)...); err == nil {
			t.Fatal("judged with its agents down")
		}
	}
	fail()
	kinds() // it tries again by itself
	fail()
	fail()
	kinds("council")
	c.press("x")
	c.update(c.press("enter")())
	if got := show(t, dir, id); got.Status != "closed" {
		t.Fatal(got.Status, c.m.message)
	}
	kinds()

	// A ticket with a verdict has no council row, so a failed second look
	// at it is listed as a run.
	id = ok(t, dir, "", "new", "Judge me again")
	answer("easy")
	if _, err := mola(t, "", "-C", dir, "triage"); err != nil {
		t.Fatal(err)
	}
	fail("-force", id)
	kinds("failed", "approval")
	ok(t, dir, "", "close", id)
	kinds()
}

// The council's flow is never polled, so n runs mola triage.
func TestFlowsRunsTheCouncil(t *testing.T) {
	t.Setenv("MOLA_TEST_MAIN", "1")
	dir, answer := councilDir(t)
	old := launchWait
	launchWait = 20 * time.Second // it returns as soon as the worker does
	t.Cleanup(func() { launchWait = old })
	id := ok(t, dir, "", "new", "Judge me")
	c := nativeConsole(t, dir)
	c.m.tab = tabFlows
	c.refresh()
	c.choose("triage   ·   council")
	if got := c.text(); !strings.Contains(got, "n triage now") {
		t.Fatal(got)
	}
	c.press("n")
	if got := c.m.confirm.ask; !strings.HasPrefix(got, "Run the council in ") || !strings.Contains(got, "judges every ticket waiting for it, one at a time, also those Mola stopped trying") {
		t.Fatal(got)
	}
	c.update(c.press("y")())
	if got := c.m.message; !strings.HasPrefix(got, "Triage in ") || !strings.Contains(got, " finished: judged 1 ticket · log ") {
		t.Fatal(got)
	}
	ok(t, dir, "", "label", id, "approved")

	// Among several, its result is shown like a poll's.
	answer("down")
	down := ok(t, dir, "", "new", "Judge me too")
	c.press("*")
	c.press("n")
	got := strings.Join(strings.Fields(c.text()), " ")
	if !strings.Contains(got, "triage triage in ") || !strings.Contains(got, ", which judges every ticket waiting for the council") ||
		!strings.Contains(got, "Run now 2 and triage now 1 marked, as listed above? Starts 3 workers") {
		t.Fatal(got)
	}
	c.update(c.press("y")())
	if got := c.m.message; !strings.HasPrefix(got, "1 failed. First: triage in ") || !strings.Contains(got, "judged 0 tickets; the council gave no verdict on "+down) {
		t.Fatal(got)
	}
	answer("easy")
	c.press("esc")
	c.press("*")
	c.update(c.decideBatch("n")())
	if got := c.m.message; !strings.Contains(got, " (judged 1 ticket)") {
		t.Fatal(got)
	}
}

// Approvals from before Mola recorded their flow have to be given again, but
// not for a ticket that already ran: approving it would run it a second time.
func TestOldApprovalKeepsFinishedWork(t *testing.T) {
	ticketEnv(t)
	t.Setenv("MOLA_PROJECTS", filepath.Join(t.TempDir(), "projects.yaml"))
	dir := ticketProject(t, "tickets: {prefix: mo}\nroutes: [{match: {}, flow: plan}]\n")
	if err := os.Mkdir(filepath.Join(dir, "flows"), 0o700); err != nil {
		t.Fatal(err)
	}
	const flow = "trigger: {type: ticket}\nlimits: {objective_fields: [issue], max_objective_runs: 3}\nsteps:\n  s: {shell: 'true'}\n"
	if err := os.WriteFile(filepath.Join(dir, "flows", "plan.yaml"), []byte(flow), 0o600); err != nil {
		t.Fatal(err)
	}
	done := ok(t, dir, "", "new", "Done", "-label", "approved")
	if out, err := mola(t, "", "-C", dir, "poll", "plan"); err != nil {
		t.Fatal(out, err)
	}
	fresh := ok(t, dir, "", "new", "Fresh", "-label", "approved")
	// As an earlier Mola wrote them.
	db, err := sql.Open("sqlite", filepath.Join(dir, ".mola", "tickets.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE ticket_events SET data = json_remove(data, '$.approved_flow')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	for id, want := range map[string]string{done: "done (plan): already handled by run ", fresh: "unapproved (plan): the approval doesn't record a flow"} {
		if out, err := mola(t, "", "-C", dir, "route", id); err != nil || !strings.Contains(out, want) {
			t.Errorf("%q, %v; want %q", out, err, want)
		}
	}
	c := nativeConsole(t, dir)
	c.m.tab = tabWork
	if got := c.refresh(); !strings.Contains(got, "review      → plan") || !strings.Contains(got, "unapproved  → plan") {
		t.Fatal(got)
	}
	c.choose(done)
	c.decide("c")
	if got := show(t, dir, done); got.Status != "closed" {
		t.Fatal(got.Status, c.m.message)
	}
}
