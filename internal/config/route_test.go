package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const ticketFlow = `trigger: {type: ticket}
limits: {objective_fields: [issue], max_objective_runs: 3}
steps:
  s: {shell: "true"}
`

func routeProject(t *testing.T, yaml string, flows map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "flows"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"mola.yaml": yaml}
	for name, body := range flows {
		files["flows/"+name+".yaml"] = body
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestRoutes(t *testing.T) {
	p, err := Load(routeProject(t, `tickets: {source: native}
routes:
  - {match: {type: bug, labels: [perf, parser], priority: 0}, flow: f}
  - {match: {}, flow: f}
`, map[string]string{"f": ticketFlow}))
	if err != nil {
		t.Fatal(err)
	}
	if p.Tickets.ApproveLabel != "approved" || p.Tickets.Prefix != "t" {
		t.Fatal("defaults", p.Tickets)
	}
	m := p.Routes[0].Match
	if got := m.String(); got != "type bug, label perf + parser, priority 0" {
		t.Fatal(got)
	}
	for _, c := range []struct {
		typ    string
		labels []string
		prio   int
		want   string
	}{
		{"bug", []string{"parser", "perf", "x"}, 0, ""},
		{"task", []string{"parser", "perf"}, 0, "type is task"},
		{"bug", []string{"perf"}, 0, "no label parser"},
		{"bug", []string{"parser", "perf"}, 1, "priority is 1"},
	} {
		if got := m.Check(c.typ, c.labels, c.prio, nil); (c.want == "") != (got == "") || !strings.HasPrefix(got, c.want) {
			t.Errorf("%+v: %q", c, got)
		}
	}
	if p.Routes[1].Match.Check("anything", nil, 4, nil) != "" {
		t.Error("catch-all rejected a ticket")
	}
}

func TestRouteValidation(t *testing.T) {
	manual := "steps:\n  s: {shell: 'true'}\n"
	unbounded := "trigger: {type: ticket}\nsteps:\n  s: {shell: 'true'}\n"
	for _, c := range []struct{ yaml, flow, want string }{
		{"routes: [{flow: f}]", ticketFlow, "match is required"},
		{"routes: [{match: {}, flow: nope}]", ticketFlow, "unknown flow"},
		{"routes: [{match: {}, flow: f}]", manual, "needs trigger type ticket"},
		{"routes: [{match: {}, flow: f}, {match: {type: bug}, flow: f}]", ticketFlow, "can never match"},
		{"routes: [{match: {labels: []}, flow: f}]", ticketFlow, "labels must not be empty"},
		{"routes: [{match: {type: ''}, flow: f}]", ticketFlow, "type must not be empty"},
		{"routes: [{match: {typo: bug}, flow: f}]", ticketFlow, "typo"},
		{"routes: [{match: {priority: high}, flow: f}]", ticketFlow, "high"},
		{"agents: {}", ticketFlow, "no route sends it tickets"},
		{"routes: [{match: {}, flow: f}]", unbounded, "objective_fields: [issue]"},
		{"routes: [{match: {labels: [bug, approved]}, flow: f}]", ticketFlow, "approval label approved"},
		{"tickets: {source: native, approve_label: go}\nroutes: [{match: {labels: go}, flow: f}]", ticketFlow, "approval label go"},
		{"tickets: {prefix: Mo}", ticketFlow, "tickets.prefix"},
		{"tickets: {prefix: 1a}", ticketFlow, "tickets.prefix"},
		{"tickets: {prefix: mo-}", ticketFlow, "tickets.prefix"},
	} {
		_, err := Load(routeProject(t, c.yaml, map[string]string{"f": c.flow}))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want %q, got %v", c.yaml, c.want, err)
		}
	}
}

// Native is the only source, and the default: routes no longer need one. A
// project still set to Beads is told how to move its tickets. Tickets left in
// .beads/ are ticketdb.CheckMoved's concern, not Load's: the import has to
// load the project.
func TestTicketSource(t *testing.T) {
	routes := "routes: [{match: {}, flow: f}]\n"
	for _, c := range []struct{ yaml, want string }{
		{"tickets: {source: beads}\n" + routes, "tickets.source: beads is no longer supported"},
		{"tickets: {source: beads}\n", "remove tickets.source from mola.yaml, then run mola ticket import -from-beads"},
		{"tickets: {source: dolt}\n" + routes, `unknown tickets.source "dolt" (the only source is native`},
		{"tickets: {source: Native}\n", "unknown tickets.source"},
	} {
		if _, err := Load(routeProject(t, c.yaml, map[string]string{"f": ticketFlow})); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: want %q, got %v", c.yaml, c.want, err)
		}
	}
	for _, yaml := range []string{"agents: {}\n", routes, "tickets: {source: native}\n" + routes} {
		flows := map[string]string{}
		if strings.Contains(yaml, "routes") {
			flows["f"] = ticketFlow
		}
		dir := routeProject(t, yaml, flows)
		// .beads/ doesn't stop a project loading.
		if err := os.Mkdir(filepath.Join(dir, ".beads"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(dir); err != nil {
			t.Errorf("%q: %v", yaml, err)
		}
	}
}

func TestProjectList(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "projects.yaml")
	t.Setenv("MOLA_PROJECTS", path)
	if refs, err := Projects(); err != nil || len(refs) != 0 {
		t.Fatal(refs, err)
	}
	a := routeProject(t, "agents: {}", map[string]string{})
	b := routeProject(t, "agents: {}", map[string]string{})
	if _, err := AddProject("a", a); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, dir, want string }{
		{"a", b, "already points"}, {"again", a, "already listed"}, {"x", t.TempDir(), "not a mola project"},
	} {
		if _, err := AddProject(c.name, c.dir); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.want, err)
		}
	}
	if _, err := AddProject("", b); err != nil {
		t.Fatal(err)
	}
	refs, err := Projects()
	if err != nil || len(refs) != 2 || refs[0].Dir != a || refs[1].Name != filepath.Base(b) {
		t.Fatal(refs, err)
	}
	if err := RemoveProject("a"); err != nil {
		t.Fatal(err)
	}
	if RemoveProject("a") == nil {
		t.Fatal("removed twice")
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("list should be owner-only", info.Mode(), err)
	}
	if _, err := os.Stat(filepath.Join(a, "mola.yaml")); err != nil {
		t.Fatal("removing from the list touched the project", err)
	}
}

const councilLimits = "limits: {objective_fields: [issue], max_objective_runs: 5}\n"

const councilFlow = `trigger: {type: council}
` + councilLimits + `steps:
  vote:
    parallel: {count: 3, agent: a, prompt: x, select: vote, vote_fields: [effort, scope], quorum: 2}
`

const councilYAML = `agents: {a: {harness: echo}}
tickets:
  council:
    flow: c
    step: vote
    fields: {effort: [easy, hard], scope: [narrow, broad]}
`

func TestCouncilRoutes(t *testing.T) {
	p, err := Load(routeProject(t, councilYAML+`routes:
  - {match: {type: bug, council: {effort: easy, scope: [narrow, broad]}}, flow: f}
  - {match: {}, flow: f}
`, map[string]string{"f": ticketFlow, "c": councilFlow}))
	if err != nil {
		t.Fatal(err)
	}
	m := p.Routes[0].Match
	if got := m.String(); got != "type bug, council effort easy, council scope narrow or broad" {
		t.Fatal(got)
	}
	for _, c := range []struct {
		typ     string
		council map[string]string
		want    string
	}{
		{"bug", map[string]string{"effort": "easy", "scope": "broad"}, ""},
		{"task", nil, "type is task"}, // other conditions first: no need to wait
		{"bug", nil, CouncilPending},
		{"bug", map[string]string{"scope": "broad"}, "the council split on effort"},
		{"bug", map[string]string{"effort": "hard", "scope": "broad"}, "the council says effort is hard, not easy"},
	} {
		if got := m.Check(c.typ, nil, 0, c.council); got != c.want && !(c.want != "" && strings.HasPrefix(got, c.want)) {
			t.Errorf("%+v: %q", c, got)
		}
	}
}

func TestCouncilValidation(t *testing.T) {
	flows := func(council string) map[string]string { return map[string]string{"f": ticketFlow, "c": council} }
	route := "routes: [{match: {council: {effort: easy}}, flow: f}, {match: {}, flow: f}]\n"
	for _, c := range []struct {
		yaml  string
		flows map[string]string
		want  string
	}{
		{"agents: {a: {harness: echo}}\n" + route, map[string]string{"f": ticketFlow}, "council needs tickets.council"},
		{"agents: {a: {harness: echo}}\nroutes: [{match: {}, flow: f}]\n", flows(councilFlow), "tickets.council doesn't name it"},
		{councilYAML + "routes: [{match: {council: {size: big}}, flow: f}]\n", flows(councilFlow), "size is not in tickets.council.fields"},
		{councilYAML + "routes: [{match: {council: {effort: medium}}, flow: f}]\n", flows(councilFlow), `can't be "medium"`},
		{councilYAML + "routes: [{match: {council: {effort: []}}, flow: f}]\n", flows(councilFlow), "must not be empty"},
		{strings.Replace(councilYAML, "flow: c", "flow: f", 1) + route, map[string]string{"f": ticketFlow}, "needs trigger type council"},
		{strings.Replace(councilYAML, "step: vote", "step: nope", 1) + route, flows(councilFlow), "must be a parallel step with select: vote"},
		{strings.Replace(councilYAML, "easy, hard", "Easy, hard", 1) + route, flows(councilFlow), "must be lower case"},
		{strings.Replace(councilYAML, "scope: [narrow, broad]", "size: [s]", 1) + route, flows(councilFlow), "must list size in vote_fields"},
		{councilYAML + route, flows(strings.Replace(councilFlow, "select: vote, vote_fields: [effort, scope], quorum: 2", "select: all", 1)), "select: vote"},
		// A quorum of half the branches or fewer lets a tie pick the route.
		{councilYAML + route, flows(strings.Replace(councilFlow, ", quorum: 2", "", 1)), "needs quorum: 2 or more"},
		{councilYAML + route, flows(strings.Replace(councilFlow, "count: 3", "count: 4", 1)), "needs quorum: 3 or more"},
		{councilYAML + route, flows(strings.Replace(councilFlow, councilLimits, "", 1)), "council flows need limits.objective_fields: [issue]"},
		{councilYAML + route, flows(strings.Replace(councilFlow, "[issue]", "[id]", 1)), "council flows need limits.objective_fields: [issue]"},
		// A failed call has no price, so one outage would use up a cost limit.
		{councilYAML + route, flows(strings.Replace(councilFlow, "max_objective_runs: 5", "max_objective_cost_usd: 1, reserve_usd: 0.1", 1)), "can't use max_objective_cost_usd"},
		{councilYAML + route, flows(strings.Replace(councilFlow, "max_objective_runs: 5", "max_objective_runs: 5, max_objective_cost_usd: 1, reserve_usd: 0.1", 1)), "can't use max_objective_cost_usd"},
		{councilYAML + "settings: {limits: {objective_fields: [issue], max_objective_cost_usd: 1, reserve_usd: 0.1}}\n" + route, flows(councilFlow), "settings.limits"},
		{councilYAML + route, flows(strings.Replace(councilFlow, "max_objective_runs: 5", "max_objective_runs: 3", 1)), "needs max_objective_runs: 4 or more"},
		{councilYAML + "routes: [{match: {council: {}}, flow: f}]\n", flows(councilFlow), "council must not be empty"},
	} {
		_, err := Load(routeProject(t, c.yaml, c.flows))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want %q, got %v", c.yaml, c.want, err)
		}
	}
}

// A verdict holds only for the council that gave it, and rewriting the files
// without changing what they say doesn't pay for it again.
func TestCouncilHash(t *testing.T) {
	const yaml = "# comment\nagents:\n  a: {harness: mine, model: m1}\n  pool: {pool: [a, b], strategy: ucb}\n  b: {harness: echo}\n  other: {harness: echo}\n" +
		"harnesses: {mine: {command: [cat]}, unused: {command: [cat]}}\n" +
		"tickets: {council: {flow: c, step: vote, fields: {effort: [easy, hard]}}}\nroutes: [{match: {}, flow: f}]\n"
	const flow = "trigger: {type: council}\n" + councilLimits + "steps:\n" +
		"  vote:\n    parallel: {agent: pool, prompt_file: p.md, count: 3, select: vote, vote_fields: [effort, size], quorum: 2}\n    next: after\n" +
		"  after: {shell: 'true'}\n"
	hash := func(yaml, flow, prompt string) string {
		t.Helper()
		dir := routeProject(t, yaml, map[string]string{"f": ticketFlow, "c": flow})
		if err := os.WriteFile(filepath.Join(dir, "p.md"), []byte(prompt), 0o644); err != nil {
			t.Fatal(err)
		}
		p, err := Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		h, err := p.CouncilHash()
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	base := hash(yaml, flow, "judge")
	edit := func(s, old, new string) string {
		t.Helper()
		if !strings.Contains(s, old) {
			t.Fatalf("no %q to change", old)
		}
		return strings.Replace(s, old, new, 1)
	}
	for name, h := range map[string]string{
		"comment":        hash(edit(yaml, "# comment", "# another"), flow, "judge"),
		"layout":         hash(edit(yaml, "{harness: mine, model: m1}", "\n    model: m1\n    harness: mine"), flow, "judge"),
		"unused agent":   hash(edit(yaml, "other: {harness: echo}", "other: {harness: echo, model: x}"), flow, "judge"),
		"unused harness": hash(edit(yaml, "unused: {command: [cat]}", "unused: {command: [tac]}"), flow, "judge"),
		"run limit":      hash(yaml, edit(flow, "max_objective_runs: 5", "max_objective_runs: 9"), "judge"),
		"new group":      hash(yaml, edit(flow, "max_objective_runs: 5", "max_objective_runs: 5, objective_group: two"), "judge"),
		"description":    hash(yaml, "description: sizes tickets\n"+flow, "judge"),
		"routes":         hash(edit(yaml, "match: {}", "match: {type: bug}"), flow, "judge"),
	} {
		if h != base {
			t.Errorf("%s changed the hash", name)
		}
	}
	for name, h := range map[string]string{
		"values":     hash(edit(yaml, "[easy, hard]", "[easy, medium, hard]"), flow, "judge"),
		"pool agent": hash(edit(yaml, "model: m1", "model: m2"), flow, "judge"),
		"pool":       hash(edit(yaml, "strategy: ucb", "strategy: thompson"), flow, "judge"),
		"harness":    hash(edit(yaml, "mine: {command: [cat]}", "mine: {command: [tac]}"), flow, "judge"),
		"quorum":     hash(yaml, edit(flow, "quorum: 2", "quorum: 3"), "judge"),
		"prompt":     hash(yaml, flow, "judge harder"),
		"first step": hash(yaml, "trigger: {type: council}\n"+councilLimits+"steps:\n  after: {shell: 'true'}\n"+flow[strings.Index(flow, "  vote:"):strings.Index(flow, "  after:")], "judge"),
	} {
		if h == base {
			t.Errorf("%s did not change the hash", name)
		}
	}
}
