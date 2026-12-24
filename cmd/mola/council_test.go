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
