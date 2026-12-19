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
		if got := m.Check(c.typ, c.labels, c.prio); (c.want == "") != (got == "") || !strings.HasPrefix(got, c.want) {
			t.Errorf("%+v: %q", c, got)
		}
	}
	if p.Routes[1].Match.Check("anything", nil, 4) != "" {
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
		yaml := c.yaml
		if strings.HasPrefix(yaml, "routes:") {
			yaml = "tickets: {source: beads}\n" + yaml
		}
		_, err := Load(routeProject(t, yaml, map[string]string{"f": c.flow}))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want %q, got %v", c.yaml, c.want, err)
		}
	}
}

func TestTicketSource(t *testing.T) {
	routes := "routes: [{match: {}, flow: f}]\n"
	for _, c := range []struct {
		yaml  string
		beads bool // the project has a .beads directory
		want  string
	}{
		{routes, false, "mola.yaml: tickets.source is required with routes. Routes read Beads (bd) until now: set tickets: {source: beads} to keep that"},
		{routes, true, "tickets.source is required with routes"},
		{"tickets: {source: dolt}\n" + routes, false, `unknown tickets.source "dolt"`},
		{"tickets: {source: Native}\n", false, "unknown tickets.source"},
		{"agents: {}\n", true, "has .beads/ but no tickets.source"},
	} {
		dir := routeProject(t, c.yaml, map[string]string{"f": ticketFlow})
		if c.beads {
			if err := os.Mkdir(filepath.Join(dir, ".beads"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q beads=%v: want %q, got %v", c.yaml, c.beads, c.want, err)
		}
	}
	for _, c := range []struct {
		yaml  string
		beads bool
		want  string
	}{
		{"agents: {}\n", false, SourceNative}, // new projects are native
		{"tickets: {source: beads}\n" + routes, false, SourceBeads},
		{"tickets: {source: native}\n" + routes, true, SourceNative}, // stated, so not ambiguous
		{"tickets: {source: beads}\n", true, SourceBeads},
	} {
		flows := map[string]string{}
		if strings.Contains(c.yaml, "routes") {
			flows["f"] = ticketFlow
		}
		dir := routeProject(t, c.yaml, flows)
		if c.beads {
			if err := os.Mkdir(filepath.Join(dir, ".beads"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		p, err := Load(dir)
		if err != nil || p.Tickets.Source != c.want {
			t.Errorf("%q beads=%v: want %s, got %v", c.yaml, c.beads, c.want, err)
		}
	}
	// A repository that uses Beads without Mola has no mola.yaml to fix, and
	// commands such as route -all load the current directory.
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".beads"), 0o700); err != nil {
		t.Fatal(err)
	}
	if p, err := Load(dir); err != nil || p.Tickets.Source != SourceNative {
		t.Errorf(".beads/ without mola.yaml: want native, got %v", err)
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
