package server

import (
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
	"github.com/mlloyd5/mola/internal/trigger"
)

const approveBugs = "project_usd_per_day: 5\nautonomy: {approve: {type: bug}, close: accepted}\n"

// own writes the settings.yaml of this test.
func own(t *testing.T, text string) {
	t.Helper()
	path := os.Getenv("MOLA_SETTINGS")
	if filepath.Base(path) != "own.yaml" {
		path = filepath.Join(t.TempDir(), "own.yaml")
		t.Setenv("MOLA_SETTINGS", path)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// age makes every ticket look as if nobody had touched it for a while.
func (b *board) age() {
	b.t.Helper()
	db, err := sql.Open("sqlite", ticketdb.Path(b.srv.Engine.Project))
	b.check(err)
	defer db.Close()
	_, err = db.Exec(`UPDATE tickets SET updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-3 minutes')`)
	b.check(err)
}

func (b *board) filed(s *ticketdb.Store, typ string, labels ...string) ticketdb.Ticket {
	b.t.Helper()
	tk, err := s.Create(b.t.Context(), op, ticketdb.New{Title: "T", Type: typ, Labels: labels})
	b.check(err)
	return tk
}

func get(t *testing.T, s *ticketdb.Store, id string) ticketdb.Ticket {
	t.Helper()
	tk, err := s.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

func TestPollApprovesWhatTheSettingsApprove(t *testing.T) {
	own(t, approveBugs)
	b, s := newNative(t)
	bug, task := b.filed(s, "bug"), b.filed(s, "task")
	if b.run("fix") != 0 {
		t.Fatal("ran a ticket that somebody may still be writing")
	}
	b.age()
	if b.run("plan") != 0 || len(get(t, s, bug.ID).Labels) != 0 {
		t.Fatal("the poll of another flow approved it")
	}
	if b.run("fix") != 1 || b.run("plan") != 0 || b.run("fix") != 0 {
		t.Fatal("want one run, in fix")
	}
	if got := get(t, s, bug.ID); got.ApprovedBy != "settings" || got.ApprovedFlow != "fix" {
		t.Fatalf("%+v", got)
	}
	if got := get(t, s, task.ID); len(got.Labels) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestNothingIsApprovedWithoutSettings(t *testing.T) {
	for _, text := range []string{"", "project_usd_per_day: 5\n", "project_usd_per_day: 5\nautonomy: {approve: never, close: accepted}\n"} {
		own(t, text)
		b, s := newNative(t)
		bug := b.filed(s, "bug")
		b.age()
		if b.run("fix") != 0 || get(t, s, bug.ID).Revision != 1 {
			t.Fatalf("%q approved it", text)
		}
		if list, err := Approvable(t.Context(), b.srv.Engine.Project, b.srv.Engine.Store); err != nil || len(list) != 0 {
			t.Fatal(list, err)
		}
	}
}

// Starting one ticket by hand is no word about the others.
func TestStartingATicketApprovesNoOther(t *testing.T) {
	own(t, approveBugs)
	b, s := newNative(t)
	mine, other := b.filed(s, "bug", "approved"), b.filed(s, "bug")
	b.age()
	fl := b.srv.Engine.Project.Flows["fix"]
	runs, err := b.srv.PollTickets(t.Context(), fl, b.poll["fix"].(*trigger.Tickets), []string{mine.ID})
	if err != nil || len(runs) != 1 || len(get(t, s, other.ID).Labels) != 0 {
		t.Fatal(runs, err, get(t, s, other.ID))
	}
	list, err := Approvable(t.Context(), b.srv.Engine.Project, b.srv.Engine.Store)
	if err != nil || len(list) != 1 || list[0].Ticket.ID != other.ID || list[0].Flow != "fix" {
		t.Fatal(list, err)
	}
}

func TestQueuedApprovalIsWithdrawn(t *testing.T) {
	own(t, approveBugs)
	b, s := newNative(t)
	id := b.filed(s, "bug").ID
	b.age()
	b.check(b.srv.approve(t.Context(), b.srv.Engine.Project.Flows["fix"]))
	if b.queue("fix") != 1 {
		t.Fatal("not queued")
	}
	own(t, "project_usd_per_day: 5\n")
	if b.run("fix") != 0 {
		t.Fatal("ran on the word of settings that say something else now")
	}
	b.inboxEmpty()
	if d := ticket.Decide(b.srv.Engine.Project, get(t, s, id).Common(), true); d.State != ticket.Unapproved {
		t.Fatal(d)
	}

	// So is one for a ticket that a run filed, once theirs don't count.
	const alsoRuns = "project_usd_per_day: 5\nautonomy: {approve: {type: bug, filed_by_runs: true}}\n"
	own(t, alsoRuns)
	b, s = newNative(t)
	r, err := b.srv.Engine.Run(t.Context(), b.srv.Engine.Project.Flows["plan"], event.Event{ID: "x"})
	b.check(err)
	_, err = s.Create(t.Context(), ticketdb.Actor{Run: r.ID}, ticketdb.New{Title: "found", Type: "bug"})
	b.check(err)
	b.age()
	b.check(b.srv.approve(t.Context(), b.srv.Engine.Project.Flows["fix"]))
	if b.queue("fix") != 1 {
		t.Fatal("not queued")
	}
	own(t, strings.Replace(alsoRuns, "true", "false", 1))
	if b.run("fix") != 0 {
		t.Fatal("ran a run's ticket, and the settings no longer allow those")
	}
}

// Work that a run filed for a ticket of the owner is one step away from them,
// and what is found while working on that is two.
func TestFilerKnowsTheTicketOfARun(t *testing.T) {
	own(t, "project_usd_per_day: 5\nautonomy: {approve: {type: bug, filed_by_runs: true}}\n")
	b, s := newNative(t)
	ctx, st, fl := t.Context(), b.srv.Engine.Store, b.srv.Engine.Project.Flows["fix"]
	started := func(id string) string {
		r, err := b.srv.Engine.Run(ctx, fl, event.Event{ID: "e" + id, Data: map[string]any{"issue": id}})
		b.check(err)
		return r.ID
	}
	mine := b.filed(s, "task")
	first, err := s.Create(ctx, ticketdb.Actor{Run: started(mine.ID)}, ticketdb.New{Title: "first", Type: "bug"})
	b.check(err)
	_, err = s.Create(ctx, ticketdb.Actor{Run: started(first.ID)}, ticketdb.New{Title: "second, and doesn't say where from", Type: "bug"})
	b.check(err)
	// A flow for a ticket can start a helper, whose event names none.
	t.Setenv("MOLA_RUN_ID", started(first.ID))
	helper, err := b.srv.Engine.Run(ctx, b.srv.Engine.Project.Flows["plan"], event.Event{ID: "helper"})
	b.check(err)
	t.Setenv("MOLA_RUN_ID", "")
	_, err = s.Create(ctx, ticketdb.Actor{Run: helper.ID}, ticketdb.New{Title: "found by a helper", Type: "bug"})
	b.check(err)
	b.age()
	list, err := Approvable(ctx, b.srv.Engine.Project, st)
	if err != nil || len(list) != 1 || list[0].Ticket.ID != first.ID {
		t.Fatal(list, err)
	}
	if list, err := Approvable(ctx, b.srv.Engine.Project, nil); err != nil || len(list) != 0 {
		t.Fatal(list, err) // no database, so no run is known
	}
}

const cappedFlow = "trigger: {type: ticket}\nlimits: {objective_fields: [issue], max_objective_runs: 2}\nsteps:\n  s: {agent: a, prompt: hi, next: t}\n  t: {agent: a, prompt: hi}\n"

// A run that the cap ends gives a ticket back only if the settings gave it.
func TestCapReleasesWhatTheSettingsApproved(t *testing.T) {
	for _, bySettings := range []bool{true, false} {
		own(t, "project_usd_per_day: 1.5\nautonomy: {approve: {type: bug}}\n")
		b, s := newNativeFiles(t, map[string]string{
			"mola.yaml":      "agents: {a: {harness: h}}\nharnesses: {h: {command: [cat]}}\nroutes: [{match: {type: bug}, flow: fix}]\n",
			"flows/fix.yaml": cappedFlow,
		}, func(src ticket.Source) ticket.Source { return src })
		var labels []string
		if !bySettings {
			labels = []string{"approved"}
		}
		id := b.filed(s, "bug", labels...).ID
		b.age()
		claim := func() {
			tk := get(t, s, id)
			_, err := s.Claim(t.Context(), ticketdb.Actor{Run: b.runs("fix")[0].ID}, id, strconv.FormatInt(tk.Revision, 10))
			b.check(err)
		}
		runs, err := b.srv.poll(t.Context(), b.srv.Engine.Project.Flows["fix"], b.poll["fix"], claim)
		if len(runs) != 1 || !runs[0].HitDailyCap() || err != nil && !errors.Is(err, store.ErrDailyCap) {
			t.Fatal(runs, err)
		}
		got := get(t, s, id)
		if bySettings != (got.Status == ticketdb.StatusOpen) || !slices.Contains(got.Labels, "approved") {
			t.Fatalf("by settings: %t, now %+v", bySettings, got)
		}
		failures, err := b.srv.Engine.Store.Failures(t.Context(), time.Now().Add(-time.Hour), 9, func(store.Run) bool { return false })
		if err != nil || bySettings != (len(failures) == 0) {
			t.Fatal(failures, err)
		}
	}
}

// The ticket starts again also if the run hadn't claimed it yet, once there is
// money again.
func TestCapBeforeTheClaim(t *testing.T) {
	const settings = "project_usd_per_day: 1.5\nautonomy: {approve: {type: bug}}\n"
	own(t, settings)
	b, s := newNativeFiles(t, map[string]string{
		"mola.yaml":      "agents: {a: {harness: h}}\nharnesses: {h: {command: [cat]}}\nroutes: [{match: {type: bug}, flow: fix}]\n",
		"flows/fix.yaml": cappedFlow,
	}, func(src ticket.Source) ticket.Source { return src })
	id := b.filed(s, "bug").ID
	b.age()
	runs, err := b.srv.PollOnce(t.Context(), b.srv.Engine.Project.Flows["fix"], b.poll["fix"])
	if len(runs) != 1 || !runs[0].HitDailyCap() || err != nil && !errors.Is(err, store.ErrDailyCap) {
		t.Fatal(runs, err)
	}
	events, err := s.Events(t.Context(), id)
	b.check(err)
	if e := events[len(events)-1]; e.Kind != "note" || e.Actor != "settings" || !strings.Contains(string(e.Data), runs[0].ID) {
		t.Fatal(events)
	}
	db, err := sql.Open("sqlite", filepath.Join(b.dir, "db"))
	b.check(err)
	defer db.Close()
	_, err = db.Exec("DELETE FROM invocations") // the next day
	b.check(err)
	if b.run("fix") != 1 {
		t.Fatal("it doesn't start again")
	}
}

// accepted is a project in Git and a finished run that holds a ticket, whose
// work is commit.
type accepted struct {
	*board
	s           *ticketdb.Store
	settler     *Settler
	id, run     string
	commit, was string
}

func (a *accepted) git(args ...string) string {
	a.t.Helper()
	out, err := exec.Command("git", append([]string{"-C", a.dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).CombinedOutput()
	if err != nil {
		a.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// sh runs shell code in the project, and exec a statement in the database.
func (a *accepted) sh(code string) {
	a.t.Helper()
	cmd := exec.Command("sh", "-ec", code)
	cmd.Dir = a.dir
	if out, err := cmd.CombinedOutput(); err != nil {
		a.t.Fatalf("%s: %v\n%s", code, err, out)
	}
}

func (a *accepted) exec(statement string, args ...any) {
	a.t.Helper()
	db, err := a.database()
	a.check(err)
	defer db.Close()
	_, err = db.Exec(statement, args...)
	a.check(err)
}

func (a *accepted) database() (*sql.DB, error) { return sql.Open("sqlite", filepath.Join(a.dir, "db")) }

func newAccepted(t *testing.T, settings, project string, reviewed bool, labels ...string) *accepted {
	t.Helper()
	own(t, settings)
	b, s := newNativeFiles(t, map[string]string{
		"mola.yaml": project + "routes: [{match: {type: bug}, flow: fix}]\n", "flows/fix.yaml": ticketFlow, ".gitignore": "db*\n.mola/\n",
	}, func(src ticket.Source) ticket.Source { return src })
	a := &accepted{board: b, s: s}
	ctx, st := t.Context(), b.srv.Engine.Store
	a.settler = &Settler{Project: b.srv.Engine.Project, Store: st, Log: slog.New(slog.DiscardHandler)}
	b.srv.Engine.Settler = a.settler
	a.git("init", "-q", "-b", "main")
	a.git("add", ".")
	a.git("commit", "-qm", "all")
	a.was = a.git("rev-parse", "HEAD")
	a.git("checkout", "-qb", "work")
	a.git("commit", "-q", "--allow-empty", "-m", "work")
	a.commit = a.git("rev-parse", "HEAD")
	a.git("checkout", "-q", "main")
	tk := b.filed(s, "bug", append(labels, "approved")...)
	a.id = tk.ID
	r, err := b.srv.Engine.Run(ctx, b.srv.Engine.Project.Flows["fix"], event.Event{ID: "x", Data: map[string]any{"issue": tk.ID}})
	b.check(err)
	a.run = r.ID
	_, err = s.Claim(ctx, ticketdb.Actor{Run: r.ID}, tk.ID, strconv.FormatInt(tk.Revision, 10))
	b.check(err)
	db, err := sql.Open("sqlite", filepath.Join(b.dir, "db"))
	b.check(err)
	defer db.Close()
	_, err = db.Exec("INSERT INTO acceptances(run_id,ticket,head,project_head,reviewed,at) VALUES(?,?,?,?,?,'')", r.ID, tk.ID, a.commit, a.was, reviewed)
	b.check(err)
	return a
}

func (a *accepted) want(status, state, reason string) {
	a.t.Helper()
	tk := get(a.t, a.s, a.id)
	got, err := a.srv.Engine.Store.Acceptance(a.t.Context(), a.run)
	if err != nil || tk.Status != status || got.State != state || !strings.Contains(got.Reason, reason) {
		a.t.Fatalf("ticket %s, acceptance %+v, want %s, %s, %s: %v", tk.Status, got, status, state, reason, err)
	}
}

func TestSettlerWaitsForTheProjectsCheckout(t *testing.T) {
	a := newAccepted(t, "autonomy: {close: accepted}\n", "", true)
	waits := a.filed(a.s, "bug", "approved")
	_, err := a.s.Link(t.Context(), op, waits.ID, ticketdb.WaitsFor, a.id, ticket.Guard{})
	a.check(err)
	a.check(a.settler.Settle(t.Context()))
	a.want(ticketdb.StatusInProgress, store.AcceptancePending, "")
	if n := a.srv.runsOf(t, a, "fix"); n != 0 {
		t.Fatal("started a ticket whose blocker isn't in the checkout yet")
	}
	// The owner merges, and the next poll follows, also with what waited.
	a.git("merge", "-q", "--ff-only", "work")
	if n := a.srv.runsOf(t, a, "fix"); n != 1 {
		t.Fatal(n, "runs")
	}
	a.want(ticketdb.StatusClosed, store.AcceptanceDone, "")
	a.check(a.settler.Settle(t.Context()))
}

func (s *Server) runsOf(t *testing.T, a *accepted, flow string) int {
	t.Helper()
	runs, err := s.PollOnce(t.Context(), s.Engine.Project.Flows[flow], a.poll[flow])
	a.check(err)
	return len(runs)
}

func TestSettlerAsksTheSettingsAgain(t *testing.T) {
	a := newAccepted(t, "autonomy: {close: accepted}\n", "", true)
	a.git("merge", "-q", "--ff-only", "work")
	for _, text := range []string{"", "autonomy: {close: never}\n", "oops: 1\n"} {
		own(t, text)
		a.check(a.settler.Settle(t.Context()))
		a.want(ticketdb.StatusInProgress, store.AcceptancePending, "")
	}
	// The last look is just before the ticket changes.
	db, err := openTickets(a.srv.Engine.Project, a.srv.Engine.Store)
	a.check(err)
	defer db.Close()
	got, err := a.srv.Engine.Store.Acceptance(t.Context(), a.run)
	a.check(err)
	a.check(a.settler.settle(t.Context(), db, *got))
	a.want(ticketdb.StatusInProgress, store.AcceptancePending, "")

	// A changed mola.yaml turns it off as well, until a restart.
	b := newAccepted(t, "autonomy: {close: accepted}\n", "", true)
	b.git("merge", "-q", "--ff-only", "work")
	b.check(os.WriteFile(filepath.Join(b.dir, "mola.yaml"), []byte("settings: {autonomy: {close: never}}\n"), 0o600))
	b.check(b.settler.Settle(t.Context()))
	b.want(ticketdb.StatusInProgress, store.AcceptancePending, "")
}

func TestSettlerLeavesATicketThatChanged(t *testing.T) {
	a := newAccepted(t, "autonomy: {close: accepted}\n", "", true)
	would := func(want ...string) {
		t.Helper()
		got, err := Accepted(t.Context(), a.srv.Engine.Project, a.srv.Engine.Store)
		if a.check(err); !slices.Equal(got, want) {
			t.Fatal(got, want)
		}
		a.want(ticketdb.StatusInProgress, store.AcceptancePending, "") // it only looks
	}
	would(a.id)
	title := "something else"
	_, err := a.s.Edit(t.Context(), op, a.id, ticket.Guard{}, ticketdb.Edit{Title: &title})
	a.check(err)
	would()
	a.check(a.settler.Settle(t.Context()))
	a.want(ticketdb.StatusInProgress, store.AcceptancePending, "") // not before its commit is there
	a.git("merge", "-q", "--ff-only", "work")
	a.check(a.settler.Settle(t.Context()))
	a.want(ticketdb.StatusInProgress, store.AcceptanceLeft, "it changed after run "+a.run)
}

func TestSettlerAdvances(t *testing.T) {
	const stages = "tickets: {stages: [build, test]}\n"
	a := newAccepted(t, "autonomy: {close: accepted}\n", stages, false, "stage:build")
	a.git("merge", "-q", "--ff-only", "work")
	a.check(a.settler.Settle(t.Context()))
	a.want(ticketdb.StatusOpen, store.AcceptanceDone, "")
	if got := get(t, a.s, a.id); !slices.Equal(got.Labels, []string{"stage:test"}) {
		t.Fatal("it needs an approval of its own for the next stage:", got.Labels)
	}
	a = newAccepted(t, "autonomy: {close: accepted}\n", stages, false, "stage:test")
	a.git("merge", "-q", "--ff-only", "work")
	a.check(a.settler.Settle(t.Context()))
	a.want(ticketdb.StatusInProgress, store.AcceptanceLeft, "nobody reviewed the work")

	// A flow that both stages use has done nobody knows which. In the first
	// one, it would do the same work again.
	a = newAccepted(t, "autonomy: {close: accepted}\n", stages, true)
	a.git("merge", "-q", "--ff-only", "work")
	a.check(a.settler.Settle(t.Context()))
	a.want(ticketdb.StatusInProgress, store.AcceptanceLeft, "it has no stage label")
	if got := get(t, a.s, a.id); !slices.Equal(got.Labels, []string{"approved"}) {
		t.Fatal(got.Labels)
	}
}

// One that can't be settled doesn't keep the others.
func TestSettlerGoesOnAfterAnError(t *testing.T) {
	a := newAccepted(t, "autonomy: {close: accepted}\n", "", true)
	db, err := sql.Open("sqlite", filepath.Join(a.dir, "db"))
	a.check(err)
	defer db.Close()
	_, err = db.Exec(`INSERT INTO acceptances(run_id,ticket,head,project_head,reviewed,at) VALUES('0','t',?,'',1,'')`, a.was) // there is no such run
	a.check(err)
	a.git("merge", "-q", "--ff-only", "work")
	if err := a.settler.Settle(t.Context()); err == nil || !strings.Contains(err.Error(), "accepted work of run 0") {
		t.Fatal(err)
	}
	a.want(ticketdb.StatusClosed, store.AcceptanceDone, "")
}
