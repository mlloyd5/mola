package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/plan"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// bench is a project that plans and starts tickets with real workers: the
// test binary run as mola (see TestMain).
type bench struct {
	t   *testing.T
	dir string
}

func (b *bench) try(args ...string) (string, error) {
	b.t.Helper()
	return mola(b.t, "", append([]string{"-C", b.dir}, args...)...)
}

func (b *bench) ok(args ...string) string {
	b.t.Helper()
	out, err := b.try(args...)
	if err != nil {
		b.t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return out
}

func (b *bench) fails(want string, args ...string) string {
	b.t.Helper()
	out, err := b.try(args...)
	if err == nil || !strings.Contains(err.Error(), want) {
		b.t.Fatalf("%v: want an error with %q, got %v", args, want, err)
	}
	return out
}

func (b *bench) write(name, text string) {
	b.t.Helper()
	path := filepath.Join(b.dir, name)
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(text), 0o644)); err != nil {
		b.t.Fatal(err)
	}
}

// ids maps the tasks of plan name to their tickets, and "" to its epic.
func (b *bench) ids(name string) map[string]string {
	b.t.Helper()
	p, err := config.Load(b.dir)
	if err != nil {
		b.t.Fatal(err)
	}
	s, err := ticketdb.OpenExisting(ticketdb.Path(p), ticketdb.OptionsFor(p))
	if err != nil {
		b.t.Fatal(err)
	}
	defer s.Close()
	ts, err := plan.Applied(b.t.Context(), s, name)
	if err != nil {
		b.t.Fatal(err)
	}
	out := map[string]string{"": ts.Epic.ID}
	for k, m := range ts.Tasks {
		out[k] = m.ID
	}
	return out
}

// contains fails for each of wants that text lacks.
func contains(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(text, w) {
			t.Errorf("no %q in:\n%s", w, text)
		}
	}
}

func setUp(t *testing.T) {
	t.Helper()
	ticketEnv(t)
	t.Setenv("MOLA_TEST_MAIN", "1")
	t.Setenv("MOLA_PROJECTS", filepath.Join(t.TempDir(), "projects.yaml"))
	// Wait for each worker to end, however slow the machine.
	old := launchWait
	launchWait = time.Minute
	t.Cleanup(func() { launchWait = old })
}

const ticketFlow = `trigger: {type: ticket}
limits: {objective_fields: [issue], max_objective_runs: 5}
`

const claimFlow = ticketFlow + `steps:
  claim: {shell: '"$MOLA_BIN" ticket claim'}
`

const stagedYAML = `tickets: {source: native, prefix: mo, stages: [build, review]}
routes:
  - {match: {labels: ["stage:review"]}, flow: review}
  - {match: {type: bug}, flow: fix}
  - {match: {type: task}, flow: build}
`

func newPlans(t *testing.T) *bench {
	t.Helper()
	setUp(t)
	b := &bench{t, t.TempDir()}
	b.write("mola.yaml", stagedYAML)
	for _, f := range []string{"build", "fix", "review"} {
		b.write("flows/"+f+".yaml", claimFlow)
	}
	return b
}

const threeTasks = `---
title: Three
---
## Tasks
### a: First
### b: Bug
type: bug
### c: Last
after: [a, b]
`

// Drive examples/plans from a goal to a closed plan, with no program outside
// this test binary but sh, sed and tee.
func TestPlansExample(t *testing.T) {
	setUp(t)
	bin := t.TempDir()
	for _, name := range []string{"sh", "sed", "tee"} {
		path, err := exec.LookPath(name)
		if err == nil {
			err = os.Symlink(path, filepath.Join(bin, name))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	b := &bench{t, filepath.Join(t.TempDir(), "work")}
	// Leave out the state of a reader who tried it in place.
	example := os.DirFS("../../examples/plans")
	for _, sub := range []string{"flows", "prompts"} {
		files, err := fs.Sub(example, sub)
		if err == nil {
			err = os.CopyFS(filepath.Join(b.dir, sub), files)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"mola.yaml", "plans/csv-export.md"} {
		text, err := fs.ReadFile(example, name)
		if err != nil {
			t.Fatal(err)
		}
		b.write(name, string(text))
	}
	b.ok("validate")
	contains(t, b.ok("plan", "check", "csv-export"), "ok: 3 tasks, 2 with nothing to wait for")

	p, err := config.Load(b.dir)
	if err != nil {
		t.Fatal(err)
	}
	quoted := regexp.MustCompile(`\{\{-?\s*quote\s+\.Event\.\w+\s*-?\}\}`)
	for _, fl := range p.Flows {
		for _, st := range fl.Steps {
			if strings.Contains(quoted.ReplaceAllString(st.Shell+st.Gate, ""), "{{") {
				t.Errorf("%s/%s puts a value in a shell unquoted", fl.Name, st.ID)
			}
		}
	}

	b.ok("run", "draft", "-set", "name=drafted", "-set", "goal=Export")
	drafted, err := os.ReadFile(filepath.Join(b.dir, "plans/drafted.md"))
	if err != nil {
		t.Fatal(err)
	}
	if shipped, _ := os.ReadFile(filepath.Join(b.dir, "plans/csv-export.md")); string(drafted) != string(shipped) {
		t.Errorf("the draft isn't the plan in the prompt:\n%s", drafted)
	}
	b.fails("failed", "run", "draft", "-set", "name=drafted", "-set", "goal=Again") // the name is taken

	contains(t, b.ok("plan", "apply", "drafted", "-yes"), "4 created, 0 changed")
	contains(t, b.ok("plan", "start", "drafted", "-yes"), "waits for endpoint", "2 runs succeeded")
	contains(t, b.ok("plan", "status", "drafted"), "answered pass")
	id := b.ids("drafted")
	for _, key := range []string{"endpoint", "docs"} {
		contains(t, b.ok("advance", id[key], "-approve"), "build → review", "approved for review")
		contains(t, b.ok("ticket", "start", id[key]), "1 run succeeded")
		b.ok("ticket", "close", id[key])
	}
	contains(t, b.ok("plan", "status", "drafted"), "button", "1 can start")
	// The flow has room for the retry of a check that refuses the first try.
	yaml, err := fs.ReadFile(example, "mola.yaml")
	if err != nil {
		t.Fatal(err)
	}
	b.write("mola.yaml", strings.Replace(string(yaml), `test -s "$MOLA_OUTPUT_FILE"`, `test "$MOLA_HOOK_ATTEMPT" = 2`, 1))
	b.ok("ticket", "label", id["button"], "check:answered")
	contains(t, b.ok("plan", "start", "drafted", "button", "-yes"), "1 run succeeded")
	b.ok("ticket", "close", id["button"])
	contains(t, b.ok("plan", "status", "drafted"), "every task is closed", "mola ticket close "+id[""])
	b.ok("ticket", "close", id[""])
	// The build ran the check, not the review that came after it.
	contains(t, b.ok("plan", "status", "drafted"), "(epic "+id[""]+", closed)", "answered pass")
	if out := b.ok("plan", "status"); !regexp.MustCompile(`(?m)^drafted +3 of 3 +closed$`).MatchString(out) {
		t.Error(out)
	}

	// The reviewer was told which run did the work.
	st, err := openExisting(p)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	runs, err := st.ListRuns(t.Context(), "review", "", 5)
	if err != nil || len(runs) != 2 || !strings.Contains(runs[0].Event, `"previous_run":"2`) || !strings.Contains(runs[0].Event, `"plan":"drafted"`) {
		t.Errorf("%+v %v", runs, err)
	}
}

func TestPlanNewAndCheck(t *testing.T) {
	b := newPlans(t)
	contains(t, b.ok("plan", "status"), "no plans yet")
	// From another directory, the path is given in full.
	file := filepath.Join(b.dir, "plans/csv-export.md")
	contains(t, b.ok("plan", "new", "csv-export"), "wrote "+file+";", "mola plan check csv-export")
	contains(t, b.fails("1 error in "+file, "plan", "check", "csv-export"), file+":24: error")
	t.Chdir(b.dir)
	contains(t, b.ok("plan", "new", "other"), "wrote plans/other.md;")
	b.fails("exists already", "plan", "new", "csv-export")
	for _, name := range []string{"csv-export", "./plans/csv-export.md", "plans/csv-export.md", file} {
		contains(t, b.fails("1 error in plans/csv-export.md", "plan", "check", name), "plans/csv-export.md:24: error: this is still the template's task")
	}
	b.fails("a plan's name is", "plan", "new", "../x")
	b.fails("a plan's name is", "plan", "new", "Up")
	b.fails("there is no plans/none.md in "+b.dir+"; write one with mola plan new none", "plan", "check", "none")
	b.fails("there is no file csv-export.md here", "plan", "check", "csv-export.md")
	b.fails("usage", "plan", "new", "x", "title", "-from", "y")
	b.fails("unknown command", "plan", "go")

	b.write("draft.md", threeTasks)
	b.write("bad.md", "no plan\n")
	b.fails("nothing was written", "plan", "new", "bad", "-from", filepath.Join(b.dir, "bad.md"))
	if _, err := os.Stat(filepath.Join(b.dir, "plans/bad.md")); !os.IsNotExist(err) {
		t.Error("a bad draft was written", err)
	}
	for _, name := range []string{"draft.md", "./draft.md", filepath.Join(b.dir, "draft.md")} {
		contains(t, b.ok("plan", "check", name), "ok: 3 tasks", "mola plan new <name> -from "+name)
	}
	// The file that is named is the one that counts, whatever plan has its name.
	b.write("csv-export.md", threeTasks)
	b.write("worktree/plans/csv-export.md", threeTasks)
	contains(t, b.ok("plan", "check", "csv-export.md"), "ok: 3 tasks", "mola plan new <name> -from csv-export.md")
	for _, command := range []string{"apply", "status", "start"} {
		b.fails("csv-export.md isn't one of this project's plans", "plan", command, "csv-export.md")
	}
	t.Chdir(filepath.Join(b.dir, "worktree"))
	contains(t, b.ok("plan", "check", "plans/csv-export.md"), "ok: 3 tasks", "mola plan new <name> -from plans/csv-export.md")
	// A run may draft a plan, from any directory.
	t.Setenv("MOLA_RUN_ID", "r1")
	t.Setenv("MOLA_PROJECT", b.dir)
	if _, err := mola(t, "", "plan", "new", "drafted", "-from", filepath.Join(b.dir, "draft.md")); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(b.dir, "plans/drafted.md")); string(got) != threeTasks {
		t.Errorf("%q", got)
	}
	if _, err := os.Stat(filepath.Join(b.dir, ".mola")); !os.IsNotExist(err) {
		t.Error("looking at plans created state", err)
	}
}

func TestOnlyTheOperatorStartsWork(t *testing.T) {
	b := newPlans(t)
	b.write("plans/x.md", threeTasks)
	b.ok("plan", "apply", "x", "-yes")
	id := b.ids("x")["a"]
	t.Setenv("MOLA_RUN_ID", "r1")
	for _, args := range [][]string{{"plan", "apply", "x", "-yes"}, {"plan", "start", "x", "-yes"}, {"ticket", "start", id, "-yes"}, {"advance", id, "-yes"}} {
		b.fails("is for the operator, not a run", args...)
	}
	b.ok("plan", "check", "x")
	b.ok("plan", "status", "x")
}

func TestPlanApplyAsks(t *testing.T) {
	b := newPlans(t)
	b.write("plans/x.md", threeTasks)
	p, err := config.Load(b.dir)
	if err != nil {
		t.Fatal(err)
	}
	apply := func(answer string, tty bool, args ...string) (string, error) {
		var out strings.Builder
		o := operator{p: p, in: strings.NewReader(answer), out: &out, errOut: &out, tty: tty}
		err := cmdPlan(t.Context(), o, append([]string{"apply", "x"}, args...))
		return out.String(), err
	}
	for _, tt := range []struct {
		answer string
		tty    bool
		want   string
	}{{"y\n", false, "pass -yes"}, {"n\n", true, "nothing changed"}, {"", true, "nothing changed"}} {
		if _, err := apply(tt.answer, tt.tty); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%+v: %v", tt, err)
		}
	}
	out, err := apply("", false, "-dry-run")
	contains(t, out, "+ epic", "+ c", "after a, b", "dry run: nothing changed")
	if _, serr := os.Stat(ticketdb.Path(p)); err != nil || !os.IsNotExist(serr) {
		t.Fatal("something was written:", err, serr)
	}
	out, err = apply("yes\n", true)
	if err != nil {
		t.Fatal(err)
	}
	contains(t, out, "Create 4 tickets? [y/N]", "next: mola plan start x")
	out, err = apply("", false) // nothing to ask about
	if err != nil {
		t.Fatal(err)
	}
	contains(t, out, "no ticket has to change")
}

// Ctrl-C ends the command's context while the question waits for an answer.
func TestCtrlCAnswersNo(t *testing.T) {
	in, typing := io.Pipe()
	defer typing.Close()
	ctx, interrupt := context.WithCancel(t.Context())
	defer interrupt()
	asked := make(chan error, 1)
	go func() {
		asked <- operator{in: in, errOut: io.Discard, tty: true}.confirm(ctx, false, "Start?", "starting", "started")
	}()
	if _, err := typing.Write([]byte("y")); err != nil { // no Enter
		t.Fatal(err)
	}
	interrupt()
	select {
	case err := <-asked:
		if err == nil || err.Error() != "nothing started" {
			t.Error(err)
		}
	case <-time.After(time.Minute):
		t.Fatal("it still waits for an answer")
	}
}

func TestPlanStart(t *testing.T) {
	b := newPlans(t)
	b.write("plans/x.md", threeTasks)
	b.fails("has not been applied: mola plan apply x", "plan", "start", "x")
	b.ok("plan", "apply", "x", "-yes")
	id := b.ids("x")
	outside := ok(t, b.dir, "", "new", "Not in the plan", "-label", "approved")
	contains(t, b.fails("pass -yes", "plan", "start", "x"), "→ build", "→ fix", "waits for a, b")
	contains(t, b.ok("plan", "start", "x", "-dry-run"), "build: 1 step", "fix: 1 step", "dry run")
	if got := show(t, b.dir, id["a"]); got.Revision != "1" {
		t.Fatal("a dry run changed a ticket", got)
	}
	// The answer covers the ones that start later, so their flow is shown too.
	b.write("flows/last.yaml", claimFlow)
	b.write("mola.yaml", strings.Replace(stagedYAML, "routes:\n", "routes:\n  - {match: {labels: [last]}, flow: last}\n", 1))
	ok(t, b.dir, "", "label", id["c"], "last")
	if out := b.ok("plan", "start", "x", "-dry-run"); strings.Contains(out, "last: 1 step") {
		t.Error("a flow that isn't started or approved is shown:", out)
	}
	contains(t, b.ok("plan", "start", "x", "-all", "-dry-run"), "build: 1 step", "fix: 1 step", "last: 1 step")
	ok(t, b.dir, "", "label", id["c"], "last", "-remove")
	b.write("mola.yaml", stagedYAML)
	if err := os.Remove(filepath.Join(b.dir, "flows/last.yaml")); err != nil {
		t.Fatal(err)
	}
	b.fails(`no ticket for a task "nope" (it has a, b, c)`, "plan", "start", "x", "nope", "-yes")

	b.write("plans/x.md", threeTasks+"\nMore.\n")
	contains(t, b.ok("plan", "start", "x", "-all", "-yes"), "warning: plans/x.md changed since it was applied", "→ build later, waits for a, b",
		"A worker for build finished: 1 run succeeded", "A worker for fix finished: 1 run succeeded")
	for _, key := range []string{"a", "b"} {
		if got := show(t, b.dir, id[key]); !strings.HasPrefix(got.Assignee, ticket.ClaimPrefix) {
			t.Errorf("%s didn't run: %+v", key, got)
		}
	}
	if got := show(t, b.dir, outside); got.Assignee != "" {
		t.Error("a ticket outside the plan ran")
	}
	if got := show(t, b.dir, id["c"]); !slices.Contains(got.Labels, "approved") || got.Assignee != "" {
		t.Errorf("-all should approve the one that waits: %+v", got)
	}
	contains(t, b.ok("plan", "status", "x"), "blocked", "a, b", "changed since it was applied", "mola advance "+id["a"])
	b.fails("nothing to start in plan x", "plan", "start", "x")
	b.ok("ticket", "close", id["a"])
	b.ok("ticket", "close", id["b"])
	// Approved for later, it is what serve would run now.
	contains(t, b.ok("poll", "build", "-ticket", id["c"]), "1 run succeeded")
}

func TestTicketStart(t *testing.T) {
	b := newPlans(t)
	b.write("mola.yaml", stagedYAML+"  - {match: {type: feature}, flow: broken}\n")
	b.write("flows/broken.yaml", strings.Replace(claimFlow, "ticket claim", "ticket claim && exit 3", 1))
	one := ok(t, b.dir, "", "new", "One")
	contains(t, b.fails("pass -yes", "ticket", "start", one), "→ build", "build: 1 step")
	contains(t, b.ok("ticket", "start", one, "-yes"), "1 run succeeded")
	b.fails("finished; check it with mola show", "ticket", "start", one)

	// An approved ticket was read already, so there is nothing to ask.
	bug := ok(t, b.dir, "", "new", "Bug", "-type", "bug", "-label", "approved")
	contains(t, b.ok("ticket", "start", bug), "→ fix", "1 run succeeded")

	// Text that an agent wrote is worth reading before approving it.
	t.Setenv("MOLA_RUN_ID", "r1")
	filed := ok(t, b.dir, "", "new", "Filed")
	t.Setenv("MOLA_RUN_ID", "")
	contains(t, b.ok("ticket", "start", filed, "-dry-run"), "filed by mola:r1; read it with mola ticket show "+filed)

	bad := ok(t, b.dir, "", "new", "Bad", "-type", "feature")
	contains(t, b.ok("ticket", "start", bad, "-yes"), "1 run failed")
	b.fails("mola ticket release "+bad+" lets it start again", "ticket", "start", bad)
	b.ok("ticket", "release", bad)
	contains(t, b.ok("ticket", "start", bad), "1 run failed")

	wait := ok(t, b.dir, "", "new", "Wait", "-blocked-by", bad)
	for id, want := range map[string]string{
		wait: "waits for " + bad,
		ok(t, b.dir, "", "new", "Epic", "-type", "epic"):   "never runs",
		ok(t, b.dir, "", "new", "Chore", "-type", "chore"): "no route in mola.yaml matches it",
		"mo-none": "mo-none",
	} {
		b.fails(want, "ticket", "start", id, "-yes")
	}
	later := ok(t, b.dir, "", "new", "Later")
	b.ok("ticket", "defer", later)
	b.fails("deferred", "ticket", "start", later, "-yes")
}

// A flow runs one ticket at a time, so a second start waits in its queue.
func TestStartBehindARunningFlow(t *testing.T) {
	b := newPlans(t)
	one := ok(t, b.dir, "", "new", "One")
	p, err := config.Load(b.dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(p.Settings.StateDir, "mola.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Enqueue(t.Context(), "build", "", "", []event.Event{{ID: "busy@1", Data: map[string]any{"issue": "busy"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Claim(t.Context(), "build"); err != nil {
		t.Fatal(err)
	}
	contains(t, b.ok("ticket", "start", one, "-yes"), "build is busy with busy@1", one+" is queued behind busy@1")
	contains(t, b.ok("plan", "status"), "no plans yet")
	// Asked again, it is still only queued.
	contains(t, b.ok("ticket", "start", one), one+" is queued behind busy@1")
}

func TestPollTicketSaysWhyNot(t *testing.T) {
	b := newPlans(t)
	one := ok(t, b.dir, "", "new", "One")
	b.fails(one+" didn't run: it is unapproved: needs label approved", "poll", "build", "-ticket", one)
	b.fails("no open ticket has that ID", "poll", "build", "-ticket", "mo-none")
	ok(t, b.dir, "", "label", one, "approved")
	b.fails("it goes to build, not fix", "poll", "fix", "-ticket", one)
	b.write("flows/hand.yaml", "steps:\n  s: {shell: 'true'}\n")
	b.fails("has no ticket trigger", "poll", "hand", "-ticket", one)
}

func TestStartQuestion(t *testing.T) {
	p := &config.Project{Tickets: config.Tickets{ApproveLabel: "approved"}}
	row := routeRow{t: ticket.Ticket{Status: "open"}, Decision: ticket.Decision{State: ticket.Unapproved, Flow: "f"}}
	approved := row
	approved.t.Labels, approved.t.ApprovedFlow = []string{"approved"}, "f"
	for want, tt := range map[string]struct{ now, later []routeRow }{
		"Start 1 ticket now?":                      {now: []routeRow{approved}},
		"Approve 1 ticket and start 1 ticket now?": {now: []routeRow{row}},
		"Approve 1 ticket and let mola serve start 1 ticket once nothing blocks it?":                          {later: []routeRow{row}},
		"Approve 3 tickets, start 1 ticket now, and let mola serve start 2 tickets once nothing blocks them?": {now: []routeRow{row}, later: []routeRow{row, row}},
	} {
		if got := (operator{p: p}).startQuestion(tt.now, tt.later); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

// mola serve can run a ticket between its approval and the worker that start
// launched, which is no failure of that worker.
func TestPollTicketThatRanAlready(t *testing.T) {
	b := newPlans(t)
	b.write("flows/build.yaml", strings.Replace(claimFlow, `'"$MOLA_BIN" ticket claim'`, "'true'", 1))
	b.write("flows/fix.yaml", strings.Replace(claimFlow, "ticket claim", "ticket claim && exit 3", 1))
	claims, plain := ok(t, b.dir, "", "new", "Claims", "-label", "stage:review"), ok(t, b.dir, "", "new", "Plain")
	for id, flow := range map[string]string{claims: "review", plain: "build"} {
		contains(t, b.ok("ticket", "start", id, "-yes"), "1 run succeeded")
		contains(t, b.ok("poll", flow, "-ticket", id), id+" ran already: run ")
	}
	bad := ok(t, b.dir, "", "new", "Bad", "-type", "bug")
	b.ok("ticket", "start", bad, "-yes")
	b.fails("it is failed", "poll", "fix", "-ticket", bad)
}

// loseWorker makes the last run of flow one whose worker was killed after it
// claimed the ticket: unfinished, with a lease that has passed.
func (b *bench) loseWorker() {
	b.t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(b.dir, ".mola/mola.db"))
	if err != nil {
		b.t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{"UPDATE inbox SET state='running', deadline=1 WHERE id=(SELECT max(id) FROM inbox)",
		"UPDATE runs SET status='running', finished_at=NULL WHERE id=(SELECT run_id FROM inbox ORDER BY id DESC LIMIT 1)"} {
		if _, err := db.Exec(q); err != nil {
			b.t.Fatal(err)
		}
	}
}

// When a worker dies, every command that meets its run says so and names the
// way out, before and after the flow's next poll. The steps must work.
func TestInterruptedRun(t *testing.T) {
	b := newPlans(t)
	b.write("plans/x.md", threeTasks)
	b.ok("plan", "apply", "x", "-yes")
	a := b.ids("x")["a"]
	for _, polled := range []bool{false, true} {
		b.ok("plan", "start", "x", "a", "-yes")
		b.loseWorker()
		if polled {
			b.ok("poll", "build")
		}
		row := regexp.MustCompile(`(?m)^a .* interrupted `)
		out := b.ok("plan", "status", "x")
		ack := regexp.MustCompile(`mola inbox ack (\d+)`).FindStringSubmatch(out)
		if ack == nil || !row.MatchString(out) {
			t.Fatalf("polled %v: no way out in\n%s", polled, out)
		}
		contains(t, out, "was interrupted", "mola ticket release "+a, "mola advance "+a)
		b.fails(ack[0], "ticket", "start", a)
		b.fails(ack[0], "advance", a)
		b.fails(ack[0], "poll", "build", "-ticket", a)
		b.ok("inbox", "ack", ack[1])
		if !polled {
			b.ok("ticket", "release", a)
			continue
		}
		contains(t, b.ok("advance", a, "-yes"), "build → review")
	}

	// A flow that claims nothing leaves the ticket free, so it can run again.
	b.write("flows/build.yaml", strings.Replace(claimFlow, `'"$MOLA_BIN" ticket claim'`, "'true'", 1))
	one := ok(t, b.dir, "", "new", "One")
	b.ok("ticket", "start", one, "-yes")
	b.loseWorker()
	_, err := b.try("ticket", "start", one)
	if err == nil {
		t.Fatal("started twice")
	}
	retry := regexp.MustCompile(`mola inbox retry (\d+)`).FindStringSubmatch(err.Error())
	if retry == nil {
		t.Fatal(err)
	}
	b.ok("inbox", "retry", retry[1])
	contains(t, b.ok("ticket", "start", one), "1 run succeeded")
}

// A run that claims nothing still counts as work on the ticket.
func TestApplyLeavesATicketWithARun(t *testing.T) {
	b := newPlans(t)
	b.write("flows/build.yaml", strings.Replace(claimFlow, `'"$MOLA_BIN" ticket claim'`, "'true'", 1))
	b.write("plans/x.md", threeTasks)
	b.ok("plan", "apply", "x", "-yes")
	b.ok("plan", "start", "x", "a", "-yes")
	b.write("plans/x.md", strings.Replace(threeTasks, "First", "Second", 1))
	contains(t, b.ok("plan", "apply", "x", "-yes"), "= a ("+b.ids("x")["a"]+") has been started", "no ticket has to change")
}

func TestAdvance(t *testing.T) {
	b := newPlans(t)
	one := ok(t, b.dir, "", "new", "One")
	b.fails("nothing has run in this project yet", "advance", one)
	b.ok("ticket", "start", one, "-yes")
	// Its flow is the one for the first stage, so that is done.
	contains(t, b.ok("advance", one), "no stage → review", " did build", "mola ticket start "+one)
	b.fails("no run holds "+one, "advance", one)
	b.ok("ticket", "label", one, "stage:review", "-remove")
	b.ok("ticket", "label", one, "stage:build")
	b.ok("ticket", "start", one, "-yes")
	contains(t, b.ok("advance", one, "-approve"), "build → review", "approved for review")
	if got := show(t, b.dir, one); !slices.Equal(got.Labels, []string{"approved", "stage:review"}) || got.Status != "open" || got.Assignee != "" {
		t.Errorf("%+v", got)
	}
	b.ok("ticket", "start", one)
	b.fails("review is the last stage; accept the work with mola ticket close", "advance", one)

	// No route for the next stage: -approve writes nothing.
	b.write("mola.yaml", `tickets: {source: native, prefix: mo, stages: [build, review, ship]}
routes:
  - {match: {labels: ["stage:review"]}, flow: review}
  - {match: {type: bug}, flow: fix}
  - {match: {type: feature}, flow: build}
`)
	before := show(t, b.dir, one)
	b.fails("can't be approved for stage ship: no route matches", "advance", one, "-approve")
	if got := show(t, b.dir, one); got.Revision != before.Revision {
		t.Error("a refused advance changed the ticket")
	}
	contains(t, b.ok("advance", one), "review → ship", "no route takes it there")
	if got := show(t, b.dir, one); slices.Contains(got.Labels, "approved") {
		t.Error("the approval of the last stage is still there")
	}
}

// The run of a ticket with no stage may have been for something else.
func TestAdvanceWithoutAStage(t *testing.T) {
	b := newPlans(t)
	const tickets = `tickets: {source: native, prefix: mo, stages: [%s]}
routes:
  - {match: {labels: ["%s"]}, flow: fix}
  - {match: {type: bug}, flow: review}
  - {match: {type: task}, flow: build}
`
	epic := ok(t, b.dir, "", "new", "All", "-type", "epic")
	for _, label := range []string{
		"stage:build", // another flow does that stage
		"other",       // one flow does both
	} {
		b.write("mola.yaml", fmt.Sprintf(tickets, "build, review", label))
		id := ok(t, b.dir, "", "new", "One")
		b.ok("ticket", "start", id, "-yes")
		contains(t, b.ok("advance", id), "no stage → build", "doesn't show that build is done")
	}
	b.write("mola.yaml", fmt.Sprintf(tickets, "build", "other"))
	id := ok(t, b.dir, "", "new", "One")
	b.ok("ticket", "start", id, "-yes")
	b.fails("build is the last stage", "advance", id)
	b.fails("advance the tickets in it", "advance", epic)
}

func TestAdvanceWithoutAStageOnTheDashboard(t *testing.T) {
	b := newPlans(t)
	id := ok(t, b.dir, "", "new", "One")
	b.ok("ticket", "start", id, "-yes")
	c := nativeConsole(t, b.dir)
	c.m.tab, c.m.width, c.m.height = tabAttention, 100, 40
	c.refresh()
	c.choose(id)
	c.ask("a")
	contains(t, strings.Join(strings.Fields(c.text()), " "), "from no stage to review (run ", " did build)?")
	c.yes()
	if got := show(t, b.dir, id); !slices.Equal(got.Labels, []string{"stage:review"}) {
		t.Error(got.Labels)
	}
}

func TestAdvanceAfterAFailedRun(t *testing.T) {
	b := newPlans(t)
	b.write("flows/build.yaml", strings.Replace(claimFlow, "ticket claim", "ticket claim && exit 3", 1))
	one := ok(t, b.dir, "", "new", "One")
	b.ok("ticket", "start", one, "-yes")
	b.fails("pass -yes", "advance", one)
	b.ok("advance", one, "-yes")
	p, err := config.Load(b.dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := openExisting(p)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if left, err := st.Failures(t.Context(), time.Now().Add(-time.Hour), 5, nil); err != nil || len(left) != 0 {
		t.Error("the accepted failure still asks for attention:", left, err)
	}
}

func TestPreview(t *testing.T) {
	b := &bench{t, t.TempDir()}
	b.write("mola.yaml", `vendors: [anthropic, openai]
hooks:
  - {name: clean, on: before, run: x, match: {agent: coder}}
agents:
  coder: {harness: claude-code, model: opus, timeout: 1h, access: edit, limits: {turns: 30, usd: 2}}
  other: {harness: codex}
  echo: {harness: echo}
  pool: {pool: [coder, other]}
`)
	b.write("flows/f.yaml", `limits: {max_cost_usd: 5, max_duration: 2h, objective_fields: [issue], max_objective_runs: 3}
steps:
  think: {agent: coder, prompt: x, next: many, after: [{name: tests, run: y, retries: 2}]}
  many:
    parallel: {count: 3, concurrency: 2, agent: other, prompt: x, branches: [{agent: echo}]}
    next: pick
  pick: {agent: pool, prompt: x, timeout: 90s, next: test}
  test: {gate: "go   test\n./...", then: done, else: fail}
  look: {agent: other, prompt: x, output: review, review_input: "{{ .RunDir }}/x.diff"}
  check:
    parallel: {agent: coder, count: 2, prompt: x}
    output: review
    review_input: x.diff
`)
	p, err := config.Load(b.dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"f: 6 steps, a run stops at $5.00 or 2h or 50 step visits, at most 3 runs for the same issue",
		"  think  agent coder: claude-code, opus, access edit, 30 turns, $2 a call (1h)",
		"           hooks: before clean, after tests (retries 2)",
		"  many   3 branches, 2 at once:",
		"           agent echo: echo, no model call (30m)",
		"           2 × agent other: codex, its default model, access not limited, cost not known (30m)",
		"  pick   agent pool, one of:",
		"           agent coder: claude-code, opus, access edit, 30 turns, $2 a call (1m30s)",
		"           agent other: codex, its default model, access not limited, cost not known (1m30s)",
		"           hooks for coder: before clean",
		"           hooks for other: none",
		"  test   gate: go test ./... (30m)",
		"  look   review of {{ .RunDir }}/x.diff, by:",
		"           agent other: codex, its default model, access not limited, cost not known (30m)",
		"  check  review of x.diff, by:",
		"           2 at once, agent coder: claude-code, opus, access edit, 30 turns, $2 a call (1h)",
		"           hooks: before clean",
	}
	if got := preview(p, "f"); !slices.Equal(got, want) {
		t.Errorf("got  %s\nwant %s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A ticket the council hasn't judged has no flow, so there is nothing to
// approve yet.
func TestStartWaitsForTheCouncil(t *testing.T) {
	setUp(t)
	dir, _ := councilDir(t)
	b := &bench{t, dir}
	b.write("mola.yaml", strings.Replace(councilYAML, "tickets:", "tickets:\n  stages: [build, review]", 1))
	b.write("flows/fix.yaml", claimFlow)
	b.write("plans/x.md", threeTasks)
	contains(t, b.ok("plan", "apply", "x", "-yes"), "the council picks its flow")
	id := b.ids("x")
	contains(t, b.fails("nothing to start", "plan", "start", "x", "-all", "-yes"), "the council has to judge it first; run mola triage "+id["a"])
	b.fails("can't start: the council has to judge it first", "ticket", "start", id["a"], "-yes")
	if got := show(t, dir, id["a"]); slices.Contains(got.Labels, "approved") {
		t.Fatal("approved without a flow")
	}
	b.ok("triage")
	contains(t, b.ok("plan", "status", "x"), "2 can start")
	contains(t, b.ok("plan", "start", "x", "a", "-yes"), "→ fix", "1 run succeeded")
	contains(t, b.ok("advance", id["a"]), "build → review")

	// Text the council hasn't seen has to be judged before it moves on too.
	b.ok("ticket", "start", id["a"], "-yes")
	b.write("mola.yaml", strings.Replace(councilYAML, "tickets:", "tickets:\n  stages: [build, review, ship]", 1))
	b.ok("ticket", "edit", id["a"], "-acceptance", "something else")
	b.fails("can't be approved for stage ship: rule 1 is", "advance", id["a"], "-approve")
	contains(t, b.ok("advance", id["a"]), "review → ship", "the council judges it next: mola triage "+id["a"])
}

// One ticket that can't be approved, or one worker that can't start, must not
// stop the others or pass unnoticed.
func TestKickoffReportsEachFailure(t *testing.T) {
	b := newPlans(t)
	b.write("plans/x.md", threeTasks)
	b.ok("plan", "apply", "x", "-yes")
	id := b.ids("x")
	p, err := config.Load(b.dir)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	o := operator{p: p, in: strings.NewReader("y\n"), out: &out, errOut: &out, tty: true}
	rows, err := o.work(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ok(t, b.dir, "", "edit", id["a"], "-title", "Changed")
	var launched [][]string
	fakeLaunch(t, func(_ *config.Project, args []string) *worker {
		launched = append(launched, args)
		return &worker{pid: 7}
	})
	err = o.kickoff(t.Context(), []routeRow{rows[id["a"]], rows[id["b"]]}, nil)
	if err == nil || !strings.Contains(err.Error(), id["a"]+" was not approved") {
		t.Error(err)
	}
	if len(launched) != 1 || !slices.Equal(launched[0], []string{"poll", "fix", "-ticket", id["b"]}) {
		t.Errorf("%q", launched)
	}
	contains(t, out.String(), "Started a worker for fix · pid 7")

	out.Reset()
	fakeLaunch(t, func(*config.Project, []string) *worker { return nil })
	if err := cmdPlan(t.Context(), o, []string{"start", "x"}); err == nil || !strings.Contains(err.Error(), "worker for") || !strings.Contains(err.Error(), "failed: no room for a log") {
		t.Error(err)
	}
	contains(t, out.String(), "Approve 1 ticket and start 2 tickets now? [y/N]")
}

// attention lists the kinds of row that the project has on Attention.
func (b *bench) attention() []string {
	b.t.Helper()
	p, err := config.Load(b.dir)
	if err != nil {
		b.t.Fatal(err)
	}
	st, err := openExisting(p)
	if err != nil {
		b.t.Fatal(err)
	}
	defer st.Close()
	sites := []*site{{name: "x", dir: b.dir, eng: &engine.Engine{Project: p, Store: st}}}
	s := snapshot{at: time.Now(), sites: sites, board: loadBoard(b.t.Context(), sites)}
	s.attention(b.t.Context())
	var out []string
	for _, r := range s.rows {
		out = append(out, r.word)
	}
	return out
}

// Whoever releases, closes or advances a ticket on the command line has dealt
// with its run, also with one that Mola stopped and whose delivery waits.
func TestDecidingOnATicketSettlesItsRuns(t *testing.T) {
	for _, tt := range []struct{ name, step string }{
		{"failed", `{shell: '"$MOLA_BIN" ticket claim && exit 3'}`},
		{"timed out", `{shell: '"$MOLA_BIN" ticket claim && sleep 20', timeout: 1s}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := newPlans(t)
			b.write("flows/build.yaml", ticketFlow+"steps:\n  s: "+tt.step+"\n")
			for _, do := range [][]string{{"ticket", "release"}, {"ticket", "close"}, {"advance", "-yes"}} {
				id := ok(t, b.dir, "", "new", "One", "-label", "stage:build")
				b.ok("ticket", "start", id, "-yes")
				if got := b.attention(); !slices.Equal(got, []string{workFailed}) {
					t.Fatalf("before %v: %v", do, got)
				}
				b.ok(append(do, id)...)
				if got := b.attention(); slices.Contains(got, workFailed) || slices.Contains(got, workCut) {
					t.Errorf("after %v: %v", do, got)
				}
				if got := b.ok("inbox"); strings.TrimSpace(got) != "[]" {
					t.Errorf("after %v: %s", do, got)
				}
				if do[1] == "release" {
					b.ok("ticket", "close", id)
				}
			}
		})
	}
}

// A ticket whose flow never claims it can fail again and again. Only the last
// run says how it stands.
func TestATicketAppearsOnceOnAttention(t *testing.T) {
	b := newPlans(t)
	b.write("flows/build.yaml", ticketFlow+"steps:\n  s: {shell: 'sleep 20', timeout: 1s}\n")
	id := ok(t, b.dir, "", "new", "One")
	b.ok("ticket", "start", id, "-yes")
	b.ok("ticket", "note", id, "try harder")
	b.write("flows/build.yaml", ticketFlow+"steps:\n  s: {shell: 'exit 3'}\n")
	b.ok("ticket", "start", id, "-yes")
	b.ok("ticket", "note", id, "even harder")
	b.ok("ticket", "start", id, "-yes")
	if got := b.attention(); !slices.Equal(got, []string{workFailed}) {
		t.Error(got)
	}
}

// Releasing a ticket under a run would let another do the same work.
func TestReleaseWhileARunWorks(t *testing.T) {
	b := newPlans(t)
	id := ok(t, b.dir, "", "new", "One")
	b.ok("ticket", "start", id, "-yes")
	b.loseWorker()
	db, err := sql.Open("sqlite", filepath.Join(b.dir, ".mola/mola.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("UPDATE inbox SET deadline=?", time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	b.fails("is still working on "+id, "ticket", "release", id)
	if got := show(t, b.dir, id); got.Status != "in_progress" {
		t.Error(got.Status)
	}
	b.ok("ticket", "release", id, "-force")
}

// Once a flow has run a ticket as often as it may, neither a note nor a higher
// limit helps, so nothing says that they do.
func TestTicketAtItsRunLimit(t *testing.T) {
	b := newPlans(t)
	flow := strings.Replace(ticketFlow, "runs: 5", "runs: 2", 1) + "steps:\n  s: {shell: 'exit 3'}\n"
	b.write("flows/build.yaml", flow)
	b.write("plans/x.md", threeTasks)
	b.ok("plan", "apply", "x", "-yes")
	a := b.ids("x")["a"]
	b.ok("plan", "start", "x", "a", "-yes")
	contains(t, b.ok("plan", "status", "x"), "mola ticket note "+a)
	b.ok("ticket", "note", a, "again")
	b.ok("plan", "start", "x", "a", "-yes")
	atLimit := func(state string) {
		t.Helper()
		out := b.ok("plan", "status", "x")
		contains(t, out, "limits.objective_group in flows/build.yaml", "mola ticket close "+a)
		if row := regexp.MustCompile(`(?m)^a .* ` + state + ` `); !row.MatchString(out) || strings.Contains(out, "ticket note") {
			t.Errorf("not %s:\n%s", state, out)
		}
		b.fails("limits.objective_group", "ticket", "start", a, "-yes")
	}
	atLimit(workFailed)
	b.ok("ticket", "note", a, "once more")
	atLimit(workSpent)
	contains(t, b.ok("route", a), "at limit (build): flow build won't run it again (max_objective_runs 2)")
	for _, args := range [][]string{{"route", "-json"}, {"route", "-json", a}} {
		contains(t, b.ok(args...), `"state":"at limit","flow":"build","rule":3,"why":"flow build won't run it again (max_objective_runs 2)`)
	}
	b.write("flows/build.yaml", strings.Replace(flow, "runs: 2", "runs: 9", 1))
	atLimit(workSpent)
	contains(t, b.ok("route", a), "flow build won't run it again (max_objective_runs was 2 in the first run and is 9 now, but the first run for a piece of work fixes it); "+
		"that takes a new limits.objective_group in flows/build.yaml, since changing the number isn't enough")
	b.write("flows/build.yaml", strings.Replace(flow, "runs: 2", "runs: 9, objective_group: again", 1))
	contains(t, b.ok("ticket", "start", a, "-yes"), "1 run failed")
}

// The dashboard says it too, and starts and approves nothing that would fail.
func TestRunLimitOnTheDashboard(t *testing.T) {
	c := newConsole(t)
	c.write("web/flows/fix.yaml", strings.Replace(ticketFlow, "runs: 5", "runs: 1", 1)+"steps:\n  s: {shell: 'exit 3'}\n")
	tk := c.create("web", ticketdb.New{Title: "One", Type: "task"})
	c.m.tab = tabWork
	c.refresh()
	eng, err := c.m.sites[1].engine()
	c.check(err)
	run, err := eng.Run(t.Context(), eng.Project.Flows["fix"], event.Event{ID: tk.ID + "@1", Data: map[string]any{"issue": tk.ID}})
	c.check(err)
	c.claim("web", tk.ID, run.ID)
	c.refresh()
	c.choose(tk.ID)
	contains(t, c.m.rows()[c.m.pos].why("n"), "its run failed; flow fix won't run it again", "limits.objective_group in flows/fix.yaml", "c accepts it")
	c.ask("r")
	contains(t, strings.Join(strings.Fields(c.text()), " "), "Flow fix won't run it again")
	c.yes()
	c.refresh()
	c.choose(tk.ID)
	row := c.m.rows()[c.m.pos]
	if row.word != workSpent || slices.ContainsFunc(row.actions, func(a action) bool { return a.key == "n" || a.key == "a" }) {
		t.Errorf("%s %v", row.word, row.actions)
	}
}

// A flow that serve can't poll keeps its tickets waiting without a word unless
// their rows say why.
func TestServeThatCantRunAFlow(t *testing.T) {
	b := newPlans(t)
	id := ok(t, b.dir, "", "new", "One", "-label", "approved")
	b.write("plans/x.md", threeTasks)
	b.ok("plan", "apply", "x", "-yes")
	a := b.ids("x")["a"]
	b.ok("ticket", "label", a, "approved")
	st, err := store.Open(filepath.Join(b.dir, ".mola/mola.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const why = "mola serve can't run build: config changed since mola started; restart it (mola.yaml)"
	if err := st.PollFailed(t.Context(), "build", "config changed since mola started; restart it (mola.yaml)", time.Minute); err != nil {
		t.Fatal(err)
	}
	contains(t, b.ok("route"), why)
	contains(t, b.ok("route", id), why)
	contains(t, b.ok("plan", "status", "x"), "a: "+why)
	if got := b.attention(); !slices.Contains(got, "broken") {
		t.Error(got)
	}
	if err := st.PollWorked(t.Context(), "build"); err != nil {
		t.Fatal(err)
	}
	if got := b.attention(); slices.Contains(got, "broken") || strings.Contains(b.ok("route"), "can't run") {
		t.Error(got)
	}
}
