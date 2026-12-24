package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
