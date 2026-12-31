package config

import (
	"os"
	"strings"
	"testing"
)

const fixAgents = "agents:\n  a: {harness: echo}\n"

// reviewWith is a flow of a review with a fix, and more steps.
func reviewWith(limits, review, steps string) map[string]string {
	return map[string]string{"f": "limits: {" + limits + "}\nsteps:\n  diff: {shell: x, next: look}\n  look: {agent: a, prompt: x, output: review, review_input: d, next: end" + review + "}\n  end: {shell: x}\n" + steps}
}

func TestFixOfAReview(t *testing.T) {
	for _, c := range []struct{ name, review, steps, want string }{
		{"back to the review", ", fix: mend", "  mend: {agent: a, prompt: x, next: diff}\n", ""},
		{"unknown", ", fix: mend", "", `step look: fix points to unknown step "mend"`},
		{"end of the run", ", fix: done", "", `fix points to unknown step "done"`},
		{"shell", ", fix: mend", "  mend: {shell: x, next: diff}\n", "fix: mend must be a prompt step"},
		{"parallel", ", fix: mend", "  mend: {parallel: {agent: a, count: 2, prompt: x}, next: diff}\n", "fix: mend must be a prompt step"},
		{"a review", ", fix: look", "", "fix: look must be a prompt step"},
		{"no way back", ", fix: mend", "  mend: {agent: a, prompt: x, next: end}\n", "no way leads from step mend back to look"},
		{"no next", ", fix: mend", "  mend: {agent: a, prompt: x}\n", "no way leads from step mend back to look"},
		{"without a review", "", "  mend: {agent: a, prompt: x, fix: mend}\n", "step mend: fix needs output: review"},
	} {
		p, err := project(t, fixAgents, reviewWith("", c.review, c.steps))
		if c.want != "" {
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s: %v, want %s", c.name, err, c.want)
			}
			continue
		}
		if err != nil {
			t.Fatal(c.name, err)
		}
		wantWarnings(t, c.name, p.FixWarnings())
	}
}

func TestFixWarnings(t *testing.T) {
	const mend = "  mend: {agent: a, prompt: x, next: diff}\n"
	for _, c := range []struct {
		name  string
		flows map[string]string
		want  []string
	}{
		// diff, look, mend, diff, look, end
		{"enough steps", reviewWith("max_steps: 6", ", fix: mend", mend), nil},
		{"too few steps", reviewWith("max_steps: 5", ", fix: mend", mend), []string{"f: step look: max_steps 5 leaves no room for the fix: the shortest run with it takes 6 steps; set at least 6"}},
		{"no fix", reviewWith("max_steps: 3", "", mend), nil},
		{"one visit to the review", reviewWith("", ", fix: mend, max_visits: 1", mend), []string{"f: step look: max_visits 1 of step look leaves no room for the fix"}},
		{"two visits to the review", reviewWith("", ", fix: mend, max_visits: 2", mend), nil},
		{"one visit on the way back", map[string]string{"f": "steps:\n  diff: {shell: x, next: look, max_visits: 1}\n  look: {agent: a, prompt: x, output: review, review_input: d, fix: mend}\n" + mend}, []string{"max_visits 1 of step diff leaves no room"}},
		{"one visit to a step beside", map[string]string{"f": "steps:\n  once: {shell: x, next: diff, max_visits: 1}\n  diff: {shell: x, next: look}\n  look: {agent: a, prompt: x, output: review, review_input: d, fix: mend}\n  mend: {agent: a, prompt: x, next: diff, max_visits: 1}\n"}, nil},
		{"always ran before", map[string]string{"f": "steps:\n  build: {agent: a, prompt: x, next: look}\n  look: {agent: a, prompt: x, output: review, review_input: d, fix: build}\n"}, []string{"f: step look: fix: build has no effect, because the run always comes through step build before"}},
		{"can run before", map[string]string{"f": "steps:\n  g: {gate: x, then: build, else: look}\n  build: {agent: a, prompt: x, next: look}\n  look: {agent: a, prompt: x, output: review, review_input: d, fix: build}\n"}, nil},
	} {
		p, err := project(t, fixAgents, c.flows)
		if err != nil {
			t.Fatal(c.name, err)
		}
		wantWarnings(t, c.name, p.FixWarnings(), c.want...)
	}
}

func TestFindingsAndViolations(t *testing.T) {
	const both = "autonomy: {findings: fix, violations: retry}"
	for _, c := range []struct {
		name, settings, project string
		fixes, retries          bool
		from                    string // of autonomy.findings
	}{
		{"no file", "", "", false, false, "default"},
		{"empty", "autonomy: {}", "", false, false, "default"},
		{"both", both, "", true, true, "settings.yaml"},
		{"written out", "autonomy: {findings: record, violations: stop}", "", false, false, "settings.yaml"},
		{"one", "autonomy: {violations: retry}", "", false, true, "default"},
		{"off for this project", both + "\nprojects: {~/repos/shop: {autonomy: {findings: record}}}", "", false, true, "settings.yaml, ~/repos/shop"},
		{"on for this project", "projects: {~/repos/shop: {autonomy: {findings: fix}}}", "", true, false, "settings.yaml, ~/repos/shop"},
		{"stricter mola.yaml", both, "settings: {autonomy: {findings: record}}", false, true, "mola.yaml"},
		{"looser mola.yaml", "", "settings: {" + both + "}", false, false, "default"},
		{"a mistake", both + "\nx: 1", "", false, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := newOwner(t, c.settings, c.project+"\n")
			p := o.load()
			s, _ := p.SettingsNow()
			if s.Autonomy.Fixes() != c.fixes || s.Autonomy.Retries() != c.retries {
				t.Errorf("fixes %t, retries %t", s.Autonomy.Fixes(), s.Autonomy.Retries())
			}
			v, err := p.SettingValues()
			if c.from == "" {
				return
			}
			if err != nil || v[1].Key != "autonomy.findings" || v[1].From != c.from {
				t.Errorf("%+v %v", v, err)
			}
		})
	}
	// Two loose values stay loose, and one strict value is enough.
	o := newOwner(t, both, "settings: {"+both+"}\n")
	p := o.load()
	want := func(on bool) {
		t.Helper()
		if s, _ := p.SettingsNow(); s.Autonomy.Fixes() != on || s.Autonomy.Retries() != on {
			t.Errorf("want %t", on)
		}
	}
	want(true)
	o.write(o.dir+"/mola.yaml", "settings: {"+both+"} # edited\n")
	want(false)
	p = o.load()
	want(true)
	o.settings("autonomy: {findings: fix, violations: stop}\nautonomy2: {}")
	want(false)
	o.settings("autonomy: {findings: record, violations: stop}")
	want(false)
	o.settings(both) // looser, so it needs a restart
	want(false)
	p = o.load()
	want(true)
	// Without the file they would be off, and off counts at once.
	if err := os.Remove(o.file()); err != nil {
		t.Fatal(err)
	}
	want(false)

	for text, want := range map[string]string{
		"autonomy:\n  findings: fixed\n":   ":2: autonomy.findings: want record or fix",
		"autonomy:\n  findings: stop\n":    ":2: autonomy.findings: want record or fix",
		"autonomy: {violations: }\n":       ":1: autonomy.violations: want stop or retry",
		"autonomy: {violations: [stop]}":   ":1: autonomy.violations: want stop or retry",
		"findings: fix\n":                  ":1: unknown key findings",
		"projects: {~/a: {fix: record}}\n": ":1: unknown key fix",
	} {
		o := newOwner(t, text, "")
		if err := o.load().CheckSettings(); err == nil || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%q: %v, want %s", text, err, want)
		}
	}
	o = newOwner(t, "", "settings:\n  <<: {autonomy: {findings: all}}\n")
	if _, err := Load(o.dir); err == nil || !strings.Contains(err.Error(), "settings.autonomy.findings: want record or fix") {
		t.Error(err)
	}
}

func TestAutonomyWarnings(t *testing.T) {
	const agents = "agents: {e: {harness: claude-code, access: edit}, f: {harness: claude-code, access: full}, p: {harness: echo, protect: [x]}, n: {harness: echo}, r: {harness: claude-code, access: read}, all: {pool: [e, f]}}\n"
	o := newOwner(t, "autonomy: {violations: retry}", agents+"settings: {autonomy: {findings: fix}}\n")
	o.write(o.dir+"/flows/f.yaml", `steps:
  x: {parallel: {worktree: true, prompt: x, branches: [{agent: all}, {agent: p}, {agent: p}, {agent: n}, {agent: e}]}}
  here: {parallel: {prompt: x, branches: [{agent: r}]}}
  look: {output: review, review_input: x, parallel: {worktree: true, prompt: x, branches: [{agent: r}]}}
`)
	w, err := o.load().SettingWarnings()
	if err != nil {
		t.Fatal(err)
	}
	wantWarnings(t, "retry", w,
		"mola.yaml: settings.autonomy.findings: fix has no effect: your own settings are stricter (record)",
		"f: step x: autonomy.violations: retry has no effect for agent f, because it doesn't have access: edit",
		"has no effect for agent p,")
	o.settings("autonomy: {violations: stop, findings: fix}")
	if w, err = o.load().SettingWarnings(); err != nil || len(w) != 0 {
		t.Error(w, err)
	}
}
