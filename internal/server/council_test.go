package server

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// The council is three custom harnesses that print what the files a, b and c
// say, or fail if the file says "down", so a test sets each agent's vote.
const councilProject = `agents: {a: {harness: a}, b: {harness: b}, c: {harness: c}}
harnesses:
  a: {command: [sh, vote.sh, a]}
  b: {command: [sh, vote.sh, b]}
  c: {command: [sh, vote.sh, c]}
tickets:
  council: {flow: triage, step: vote, fields: {effort: [easy, hard]}}
routes:
  - {match: {council: {effort: easy}}, flow: fix}
  - {match: {}, flow: plan}
`

const councilFlow = `trigger: {type: council}
limits: {objective_fields: [issue], max_objective_runs: 4}
steps:
  vote:
    parallel:
      prompt: judge {{ .Event.title }}
      branches: [{agent: a}, {agent: b}, {agent: c}]
      select: vote
      vote_fields: [effort]
      quorum: 2
    else: done
`

const voteScript = `cat >/dev/null
v=$(cat "$1")
if [ "$v" = down ]; then echo "rate limited" >&2; exit 1; fi
while [ -e wait ]; do sleep 0.02; done
echo "$v"
`

// councilBoard is a board whose tickets a council judges.
type councilBoard struct {
	*board
	s *ticketdb.Store
}

func newCouncil(t *testing.T, change map[string]string) *councilBoard {
	t.Helper()
	files := map[string]string{"mola.yaml": councilProject, "flows/triage.yaml": councilFlow,
		"flows/fix.yaml": ticketFlow, "flows/plan.yaml": ticketFlow, "vote.sh": voteScript}
	maps.Copy(files, change)
	b, s := newNativeFiles(t, files, func(x ticket.Source) ticket.Source { return x })
	c := &councilBoard{b, s}
	c.votes("easy", "easy", "easy")
	return c
}

// votes sets the agents' answers on effort: "down" fails, "-" answers with
// something that isn't a vote.
func (c *councilBoard) votes(answers ...string) {
	c.t.Helper()
	for i, v := range answers {
		switch v {
		case "down":
		case "-":
			v = "I can't help with that."
		default:
			v = `{"effort": "` + v + `"}`
		}
		c.check(os.WriteFile(filepath.Join(c.dir, string(rune('a'+i))), []byte(v), 0o600))
	}
}

func (c *councilBoard) create(title string) string {
	c.t.Helper()
	a, err := c.s.Create(c.t.Context(), op, ticketdb.New{Title: title})
	c.check(err)
	return a.ID
}

func (c *councilBoard) edit(id, title string) {
	c.t.Helper()
	_, err := c.s.Edit(c.t.Context(), op, id, ticket.Guard{}, ticketdb.Edit{Title: &title})
	c.check(err)
}

// triage expects a sweep to judge want tickets with no failures.
func (c *councilBoard) triage(want int) {
	c.t.Helper()
	if n, err := c.srv.Triage(c.t.Context(), c.src, store.CouncilDue); err != nil || n != want {
		c.t.Fatalf("judged %d, want %d: %v", n, want, err)
	}
}

// fail expects a sweep to end without a verdict, for a reason.
func (c *councilBoard) fail(when store.CouncilWhen, want string) {
	c.t.Helper()
	n, err := c.srv.Triage(c.t.Context(), c.src, when)
	var none *NoVerdict
	if n != 0 || !errors.As(err, &none) || !strings.Contains(err.Error(), want) {
		c.t.Fatalf("judged %d: %v, want %q", n, err, want)
	}
}

// limits rewrites the council's limits, as an edit and a restart would.
func (c *councilBoard) limits(l string) {
	c.t.Helper()
	flow := strings.Replace(councilFlow, "max_objective_runs: 4", l, 1)
	c.check(os.WriteFile(filepath.Join(c.dir, "flows/triage.yaml"), []byte(flow), 0o600))
	p, err := config.Load(c.dir)
	c.check(err)
	c.srv.Engine.Project = p
}

func (c *councilBoard) read(id string) (ticket.Ticket, ticket.Decision) {
	c.t.Helper()
	tk, err := c.src.Show(c.t.Context(), id)
	c.check(err)
	ts := []ticket.Ticket{tk}
	p := c.srv.Engine.Project
	c.check(ticket.Judge(c.t.Context(), p, Verdicts(c.srv.Engine.Store), ts))
	return ts[0], ticket.Decide(p, ts[0], true)
}

func (c *councilBoard) want(id, state, flow string) ticket.Decision {
	c.t.Helper()
	_, d := c.read(id)
	if d.State != state || d.Flow != flow {
		c.t.Fatalf("%s is %+v, want %s %s", id, d, state, flow)
	}
	return d
}

func (c *councilBoard) approve(id string) {
	c.t.Helper()
	t, d := c.read(id)
	c.check(ticket.Approve(c.t.Context(), c.src, c.srv.Engine.Project, Verdicts(c.srv.Engine.Store), t, d))
}

// ran expects the flows to have run this often in all, after a poll.
func (c *councilBoard) ran(fix, plan int) {
	c.t.Helper()
	c.run("fix")
	c.run("plan")
	if f, p := len(c.runs("fix")), len(c.runs("plan")); f != fix || p != plan {
		c.t.Fatalf("fix ran %d times and plan %d, want %d and %d", f, p, fix, plan)
	}
}

// The council judges once, before approval. Approving, claiming and releasing
// move the ticket's revision but not what was judged.
func TestCouncilJudgesOnceBeforeApproval(t *testing.T) {
	ctx := t.Context()
	c := newCouncil(t, nil)
	id := c.create("a")
	c.want(id, ticket.Triaging, "")
	c.triage(1)
	c.want(id, ticket.Unapproved, "fix")
	c.approve(id)
	c.want(id, ticket.Routed, "fix")
	c.votes("hard", "hard", "hard")
	c.triage(0)
	c.ran(1, 0)
	if ev := c.runs("fix")[0].Event; !strings.Contains(ev, `"council":{"effort":"easy"}`) {
		t.Fatal(ev)
	}

	tk, _ := c.read(id)
	_, err := c.s.Claim(ctx, ticketdb.Actor{Run: "elsewhere"}, id, tk.Revision)
	c.check(err)
	_, err = c.s.Release(ctx, op, id, ticket.Guard{})
	c.check(err)
	_, err = c.s.AddLabel(ctx, op, id, "ui", ticket.Guard{})
	c.check(err)
	c.triage(0)
	c.want(id, ticket.Routed, "fix")
	if n := len(c.runs("triage")); n != 1 {
		t.Fatal("council runs", n)
	}
	// It may only depend on what it is judged again for.
	if ev := c.runs("triage")[0].Event; strings.Contains(ev, "labels") || strings.Contains(ev, "council") {
		t.Fatal(ev)
	}
}

// An approval is for the flow the operator saw, however the route changes.
func TestApprovalCoversOneFlow(t *testing.T) {
	ctx := t.Context()
	c := newCouncil(t, nil)
	id := c.create("a")
	c.triage(1)
	c.approve(id)

	c.edit(id, "b")
	c.want(id, ticket.Triaging, "")
	c.ran(0, 0)
	c.triage(1)
	c.want(id, ticket.Routed, "fix") // same flow: still approved

	c.votes("hard", "hard", "easy")
	c.edit(id, "c")
	c.triage(1)
	d := c.want(id, ticket.Unapproved, "plan")
	if !strings.Contains(d.Why, "approved to run fix, but now goes to plan") {
		t.Fatal(d.Why)
	}
	c.ran(0, 0)
	tk, _ := c.read(id)
	if _, err := c.s.Claim(ctx, ticketdb.Actor{Run: "r1"}, id, tk.Revision); err == nil || !strings.Contains(err.Error(), "isn't approved to run plan") {
		t.Fatal("claimed a ticket approved for another flow:", err)
	}
	c.approve(id)
	c.ran(0, 1)

	// Judging the same text again can move it too.
	c.votes("easy", "easy", "easy")
	tk, _ = c.read(id)
	if _, _, err := c.srv.Judge(ctx, c.src, tk, store.CouncilAgain); err != nil {
		t.Fatal(err)
	}
	c.want(id, ticket.Unapproved, "fix")
	// What the operator saw on screen is out of date.
	err := ticket.Approve(ctx, c.src, c.srv.Engine.Project, Verdicts(c.srv.Engine.Store), tk, ticket.Decision{Flow: "plan"})
	if err == nil || !strings.Contains(err.Error(), "now goes to fix") {
		t.Fatal(err)
	}
}

// Agents that didn't answer haven't split: the ticket is held, not sent to
// the catch-all.
func TestCouncilOutageIsNotASplit(t *testing.T) {
	for name, votes := range map[string][]string{
		"all down":              {"down", "down", "down"},
		"two down":              {"easy", "down", "down"},
		"one down, rest differ": {"easy", "hard", "down"},
		"no usable answer":      {"-", "-", "-"},
		"one usable answer":     {"easy", "-", "-"},
	} {
		for _, flow := range []string{councilFlow, strings.Replace(councilFlow, "    else: done\n", "", 1)} {
			t.Run(name, func(t *testing.T) {
				c := newCouncil(t, map[string]string{"flows/triage.yaml": flow})
				id := c.create("a")
				c.votes(votes...)
				c.fail(store.CouncilDue, "gave no verdict on "+id)
				d := c.want(id, ticket.Triaging, "")
				if d.Stuck || !strings.Contains(d.Why, "gave no verdict in 1 try and tries again after") {
					t.Fatalf("%+v", d)
				}
				c.triage(0) // not on every poll
				c.votes("easy", "easy", "easy")
				if n, err := c.srv.Triage(t.Context(), c.src, store.CouncilNow); n != 1 || err != nil {
					t.Fatal(n, err)
				}
				c.want(id, ticket.Unapproved, "fix")
			})
		}
	}
}

// Votes that are in decide, whatever happened to the rest.
func TestCouncilSplitsAndDecides(t *testing.T) {
	for name, tc := range map[string]struct {
		votes []string
		flow  string
	}{
		"majority":                 {[]string{"easy", "hard", "easy"}, "fix"},
		"majority with one down":   {[]string{"down", "easy", "Easy "}, "fix"},
		"three values":             {[]string{"easy", "medium", "hard"}, "plan"},
		"a value no route may use": {[]string{"medium", "medium", "medium"}, "plan"},
	} {
		for _, flow := range []string{councilFlow, strings.Replace(councilFlow, "    else: done\n", "", 1)} {
			t.Run(name, func(t *testing.T) {
				c := newCouncil(t, map[string]string{"flows/triage.yaml": flow})
				id := c.create("a")
				c.votes(tc.votes...)
				c.triage(1)
				c.want(id, ticket.Unapproved, tc.flow)
			})
		}
	}
}

// With else, as documented, a split isn't something to look into.
func TestCouncilSplitIsNotAFailure(t *testing.T) {
	c := newCouncil(t, nil)
	c.create("a")
	c.votes("easy", "medium", "hard")
	c.triage(1)
	failures, err := c.srv.Engine.Store.Failures(t.Context(), time.Now().Add(-time.Hour), 10, nil)
	if err != nil || len(failures) != 0 {
		t.Fatal(failures, err)
	}
}

// A council that keeps failing stops costing runs and says so.
func TestCouncilStopsTrying(t *testing.T) {
	was := councilRetries
	councilRetries = []time.Duration{-time.Second, -time.Second} // due at once
	defer func() { councilRetries = was }()
	c := newCouncil(t, nil)
	c.votes("down", "down", "down")
	id := c.create("a")
	c.create("b")
	c.create("c") // spared while the others show an outage
	c.fail(store.CouncilDue, "no agent answered on two tickets in a row, so the council stopped with 1 more waiting")
	if n := len(c.runs("triage")); n != 2 {
		t.Fatal("went on in an outage:", n)
	}
	for range 4 {
		c.fail(store.CouncilDue, "rate limited")
	}
	c.triage(0)
	if n := len(c.runs("triage")); n != 9 {
		t.Fatal("want three runs for each ticket, got", n)
	}
	d := c.want(id, ticket.Triaging, "")
	if !d.Stuck || !strings.Contains(d.Why, "gave no verdict in 3 tries") || !strings.Contains(d.Why, "mola triage tries again") || !strings.Contains(d.Why, "rate limited") {
		t.Fatalf("%+v", d)
	}
	c.votes("easy", "easy", "easy")
	if n, err := c.srv.Triage(t.Context(), c.src, store.CouncilNow); n != 3 || err != nil {
		t.Fatal(n, err)
	}
}

// Tickets whose own text makes every agent fail don't keep the council from
// the others, wherever they are in the list.
func TestCouncilGetsPastTicketsNoAgentAnswers(t *testing.T) {
	for _, bad := range []int{1, 2} {
		c := newCouncil(t, map[string]string{"vote.sh": "if grep -q refuse; then echo 'policy refusal' >&2; exit 1; fi\ncat \"$1\"\n"})
		var ids []string
		for range 4 {
			ids = append(ids, c.create("a"))
		}
		slices.Sort(ids) // as a sweep lists them
		for _, id := range ids[:bad] {
			c.edit(id, "refuse")
		}
		judged := 0
		for range bad { // two refusals look like an outage, once
			n, err := c.srv.Triage(t.Context(), c.src, store.CouncilNow)
			if err == nil || !strings.Contains(err.Error(), "policy refusal") {
				t.Fatal(n, err)
			}
			judged += n
		}
		if judged != 4-bad {
			t.Fatalf("judged %d tickets with %d bad", judged, bad)
		}
		for _, id := range ids[bad:] {
			c.want(id, ticket.Unapproved, "fix")
		}
	}
}

// The smallest run limit a project may set still outlasts an outage.
func TestCouncilRecoversWithinItsRunLimit(t *testing.T) {
	was := councilRetries
	councilRetries = []time.Duration{-time.Second, -time.Second} // due at once
	defer func() { councilRetries = was }()
	c := newCouncil(t, map[string]string{"flows/triage.yaml": strings.Replace(councilFlow,
		"max_objective_runs: 4", fmt.Sprint("max_objective_runs: ", config.MinCouncilRuns), 1)})
	id := c.create("a")
	c.votes("down", "down", "down")
	for range len(councilRetries) + 1 {
		c.fail(store.CouncilDue, "rate limited")
	}
	c.triage(0) // it has stopped trying
	c.votes("easy", "easy", "easy")
	if n, err := c.srv.Triage(t.Context(), c.src, store.CouncilNow); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	c.want(id, ticket.Unapproved, "fix")
}

// The council's own limit holds the ticket: it is neither a split nor tried
// again on every poll.
func TestCouncilRunsPerTicketAreBounded(t *testing.T) {
	c := newCouncil(t, nil)
	id := c.create("a")
	for i := range 4 {
		c.triage(1)
		c.edit(id, fmt.Sprint("edit ", i))
	}
	c.fail(store.CouncilDue, "new limits.objective_group")
	// Trying again with the same limits would be refused again.
	d := c.want(id, ticket.Triaging, "")
	if !d.Stuck || strings.Contains(d.Why, "tries again") || !strings.Contains(d.Why, "new limits.objective_group, then run mola triage "+id) {
		t.Fatalf("%+v", d)
	}
	c.triage(0)
	if n := len(c.runs("triage")); n != 5 {
		t.Fatal("council runs", n)
	}
}

// Changing the council's limits doesn't change what it said. A new group
// unblocks a ticket at its limit without judging the others again.
func TestCouncilLimitsKeepVerdicts(t *testing.T) {
	c := newCouncil(t, nil)
	judged, stuck := c.create("a"), c.create("b")
	c.triage(2)
	c.approve(judged)
	for i := range 3 {
		c.edit(stuck, fmt.Sprint("edit ", i))
		c.triage(1)
	}
	c.edit(stuck, "one too many")
	c.fail(store.CouncilDue, "max_objective_runs 4")

	c.limits("max_objective_runs: 8")
	c.want(judged, ticket.Routed, "fix")
	c.fail(store.CouncilNow, "max_objective_runs was 4 in the first run and is 8 now")

	c.limits("max_objective_runs: 8, objective_group: again")
	c.want(judged, ticket.Routed, "fix")
	if n, err := c.srv.Triage(t.Context(), c.src, store.CouncilNow); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	c.want(stuck, ticket.Unapproved, "fix")
}

// What an agent prints ends up in a terminal, from more than one command.
func TestCouncilReasonIsPlainText(t *testing.T) {
	c := newCouncil(t, map[string]string{"vote.sh": `printf 'bad\033[2J\033]0;pwn\007\342\200\256\ntext' >&2; exit 1` + "\n"})
	id := c.create("a")
	c.fail(store.CouncilDue, "bad?[2J?]0;pwn?? text")
	if d := c.want(id, ticket.Triaging, ""); !strings.Contains(d.Why, "bad?[2J?]0;pwn?? text") {
		t.Fatalf("%q", d.Why)
	}
}

// Two processes don't both pay for a verdict, and the first one stands.
func TestCouncilJudgesOnceAtATime(t *testing.T) {
	c := newCouncil(t, nil)
	id := c.create("a")
	hold := filepath.Join(c.dir, "wait")
	c.check(os.WriteFile(hold, nil, 0o600))
	var wg sync.WaitGroup
	wg.Go(func() {
		if n, err := c.srv.Triage(t.Context(), c.src, store.CouncilDue); n != 1 || err != nil {
			t.Error(n, err)
		}
	})
	for len(c.runs("triage")) == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if d := c.want(id, ticket.Triaging, ""); !strings.Contains(d.Why, "judging the ticket now") {
		t.Error(d.Why)
	}
	for _, when := range []store.CouncilWhen{store.CouncilDue, store.CouncilNow} {
		if n, err := c.srv.Triage(t.Context(), c.src, when); n != 0 || err != nil {
			t.Error(n, err)
		}
	}
	c.check(os.Remove(hold))
	wg.Wait()
	if n := len(c.runs("triage")); n != 1 {
		t.Fatal("council runs", n)
	}
}

// A sweep reads each ticket again before paying for it.
func TestCouncilSkipsTicketsClosedDuringASweep(t *testing.T) {
	c := newCouncil(t, nil)
	id := c.create("a")
	_, err := c.s.CloseTicket(t.Context(), op, id, ticket.Guard{}, false, "")
	c.check(err)
	if _, run, err := c.srv.triageOne(t.Context(), c.src, id, store.CouncilDue); run != nil || err != nil {
		t.Fatal(run, err)
	}
}

// Stopping serve during a council run leaves the ticket as if unjudged.
func TestCouncilInterrupted(t *testing.T) {
	c := newCouncil(t, nil)
	id := c.create("a")
	hold := filepath.Join(c.dir, "wait")
	c.check(os.WriteFile(hold, nil, 0o600))
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for {
			if runs, err := c.srv.Engine.Store.ListRuns(ctx, "triage", "", 1); err != nil || len(runs) > 0 {
				cancel()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	if n, err := c.srv.Triage(ctx, c.src, store.CouncilDue); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatal(n, err)
	}
	if d := c.want(id, ticket.Triaging, ""); d.Why != "rule 1 is waiting for the council" {
		t.Fatal(d.Why)
	}
	c.check(os.Remove(hold))
	c.triage(1)
}

// Judging again during an outage keeps the verdict there was.
func TestCouncilForcedFailureKeepsVerdict(t *testing.T) {
	c := newCouncil(t, nil)
	id := c.create("a")
	c.triage(1)
	c.approve(id)
	c.votes("down", "down", "down")
	tk, _ := c.read(id)
	var none *NoVerdict
	if _, _, err := c.srv.Judge(t.Context(), c.src, tk, store.CouncilAgain); !errors.As(err, &none) {
		t.Fatal(err)
	}
	c.want(id, ticket.Routed, "fix")
}

// A verdict holds only for the council that gave it, prompt files included.
func TestCouncilChangeJudgesAgain(t *testing.T) {
	c := newCouncil(t, map[string]string{"prompt.md": "judge",
		"flows/triage.yaml": strings.Replace(councilFlow, "prompt: judge {{ .Event.title }}", "prompt_file: prompt.md", 1)})
	id := c.create("a")
	c.triage(1)
	c.approve(id)
	c.check(os.WriteFile(filepath.Join(c.dir, "prompt.md"), []byte("judge harder"), 0o600))
	c.want(id, ticket.Triaging, "")
	c.ran(0, 0)
	c.triage(1)
	c.ran(1, 0)
}

// YAML reads true and 1 as text here, but agents vote with JSON's types.
func TestVerdictValues(t *testing.T) {
	pa := &config.Parallel{Count: 3, Quorum: 2}
	c := &config.Council{Fields: map[string]config.List[string]{"x": {"true", "false", "1", "2.0", "easy"}}}
	for _, v := range []struct {
		vote any
		want string
	}{{true, "true"}, {false, "false"}, {1.0, "1"}, {2.0, "2.0"}, {"1", "1"}, {" Easy", "easy"}, {3.0, ""}, {"other", ""}, {[]any{"easy"}, ""}} {
		got, why := Verdict(c, pa, &engine.StepState{Votes: map[string]engine.Vote{"x": {Value: v.vote, Count: 3, Cast: 3, Total: 3}}})
		if got == nil || got["x"] != v.want {
			t.Errorf("%v: %v %s", v.vote, got, why)
		}
	}
}

// serve judges, waits for the operator, then runs the ticket.
func TestServeJudgesThenRuns(t *testing.T) {
	c := newCouncil(t, map[string]string{"mola.yaml": councilProject + "settings: {poll_interval: 20ms}\n"})
	id := c.create("a")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- c.srv.Serve(ctx) }()
	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("never", what)
			}
		}
	}
	until("judged", func() bool { _, d := c.read(id); return d.State == ticket.Unapproved })
	c.approve(id)
	until("ran", func() bool { r := c.runs("fix"); return len(r) == 1 && r[0].FinishedAt != nil })
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if n, p := len(c.runs("triage")), len(c.runs("plan")); n != 1 || p != 0 {
		t.Fatal(n, p)
	}
}

// With hooks, a run is refused if its files were edited since Mola started.
// That says nothing about the ticket, so it is judged after the restart.
func TestEditedConfigIsNotACouncilAttempt(t *testing.T) {
	c := newCouncil(t, map[string]string{"mola.yaml": councilProject + "hooks: [{name: h, on: after, run: 'true'}]\n"})
	id := c.create("a")
	path := filepath.Join(c.dir, "flows/triage.yaml")
	c.check(os.WriteFile(path, []byte("# edited\n"+councilFlow), 0o600))
	for range 5 { // more than an outage gets
		if n, err := c.srv.Triage(t.Context(), c.src, store.CouncilDue); n != 0 || err == nil || !strings.Contains(err.Error(), "restart it (flows/triage.yaml)") {
			t.Fatal(n, err)
		}
	}
	c.want(id, ticket.Triaging, "")
	p, err := config.Load(c.dir)
	c.check(err)
	c.srv.Engine.Project = p
	c.triage(1)
	c.want(id, ticket.Unapproved, "fix")
}
