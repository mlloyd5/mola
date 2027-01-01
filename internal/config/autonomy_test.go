package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestApproveSettings(t *testing.T) {
	const cap = "project_usd_per_day: 20\n"
	for _, c := range []struct{ name, settings, project, want string }{
		{"no file", "", "", "never"},
		{"only a cap", cap, "", "never"},
		{"global", cap + "autonomy: {approve: {type: [chore, bug, bug], labels: auto-ok}}", "", "type bug or chore, label auto-ok"},
		{"label only", cap + "autonomy: {approve: {labels: [auto-ok, small], filed_by_runs: true}}", "", "label auto-ok + small, also filed by runs"},
		{"off for a project", cap + "autonomy: {approve: {type: bug}}\nprojects: {~/repos/shop: {autonomy: {approve: never}}}", "", "never"},
		// The project's block counts as a whole, or it would get a label it doesn't name.
		{"own for a project", cap + "autonomy: {approve: {type: bug, labels: auto-ok, filed_by_runs: true}}\nprojects: {~/repos/shop: {autonomy: {approve: {type: chore}}}}", "", "type chore"},
		{"another project", cap + "projects: {~/repos/other: {autonomy: {approve: {type: bug}}}}", "", "never"},
		{"mola.yaml can't turn it on", cap, "settings: {autonomy: {approve: {type: bug}}}", "never"},
		{"mola.yaml turns it off", cap + "autonomy: {approve: {type: bug}}", "settings: {autonomy: {approve: never}}", "never"},
		{"mola.yaml narrows it", cap + "autonomy: {approve: {type: [bug, chore], filed_by_runs: true}}", "settings: {autonomy: {approve: {type: [bug, task], labels: small}}}", "type bug, label small"},
		{"mola.yaml names a type", cap + "autonomy: {approve: {labels: auto-ok}}", "settings: {autonomy: {approve: {type: bug, filed_by_runs: true}}}", "type bug, label auto-ok"},
		{"nothing in common", cap + "autonomy: {approve: {type: bug}}", "settings: {autonomy: {approve: {type: chore}}}", "never"},
		{"off in mola.yaml needs no cap", "autonomy: {approve: {type: bug}}", "settings: {autonomy: {approve: never}}", "never"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newOwner(t, c.settings, c.project+"\n").load()
			s, err := p.SettingsNow()
			if err != nil || s.Autonomy.Approve.String() != c.want {
				t.Fatalf("%s, want %s, %v", s.Autonomy.Approve, c.want, err)
			}
		})
	}
}

func TestApproves(t *testing.T) {
	o := newOwner(t, "project_usd_per_day: 20\nautonomy: {approve: {type: [bug, chore], labels: [auto-ok, small]}}", "")
	p := o.load()
	for _, c := range []struct {
		typ    string
		labels []string
		want   bool
	}{
		{"bug", []string{"small", "x", "auto-ok"}, true},
		{"chore", []string{"auto-ok", "small"}, true},
		{"bug", []string{"auto-ok"}, false},
		{"bug", nil, false},
		{"task", []string{"auto-ok", "small"}, false},
	} {
		if got := p.Approves(c.typ, c.labels, true); got != c.want {
			t.Errorf("%s %v: %t", c.typ, c.labels, got)
		}
	}
	// It reads the file again, and a mistake in it turns everything off.
	o.settings("project_usd_per_day: 20\nautonomy: {approve: {type: chore}}")
	if p.Approves("bug", []string{"auto-ok", "small"}, true) {
		t.Error("approves what the settings no longer do")
	}
	p = o.load()
	o.settings("oops: 1")
	if p.Approves("chore", nil, true) {
		t.Error("approves with a broken settings.yaml")
	}
	if (&Approve{}).Match("bug", nil) || (*Approve)(nil).Match("bug", nil) {
		t.Error("never matches")
	}
}

// The project would decide what its own tickets may cost.
func TestCapInMolaYAMLIsNotEnough(t *testing.T) {
	p := newOwner(t, "autonomy: {approve: {type: bug}}", "settings: {project_usd_per_day: 1000000}\n").load()
	if err := p.CheckSettings(); err == nil || !strings.Contains(err.Error(), "autonomy.approve needs a daily cap") {
		t.Error(err)
	}
	if p.Approves("bug", nil, true) {
		t.Error("approves with the project's own cap")
	}
}

func TestBadAutonomy(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"autonomy: {approve: {}}", ":1: autonomy.approve: want never, or which tickets"},
		{"autonomy: {approve: {filed_by_runs: true}}", "autonomy.approve: want never"},
		{"autonomy: {approve: {type: ['']}}", "autonomy.approve: want never"},
		{"autonomy: {approve: {type: bug, label: x}}", "autonomy.approve: want never"},
		{"autonomy: {approve: always}", "autonomy.approve: want never"},
		{"autonomy: {close: always}", "autonomy.close: want never or accepted"},
		// A cap has to be there for the project, or nothing counts.
		{"autonomy: {approve: {type: bug}}", "autonomy.approve needs a daily cap: set project_usd_per_day as well"},
		{"projects: {~/repos/shop: {autonomy: {approve: {type: bug}, close: accepted}}}", "autonomy.approve needs a daily cap"},
	} {
		o := newOwner(t, c.text, "")
		p := o.load()
		if err := p.CheckSettings(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %s", c.text, err, c.want)
		}
		if s, err := p.SettingsNow(); err == nil || s.Autonomy.Approve.Any() || *s.Autonomy.Close != Never {
			t.Errorf("%s: %+v %v", c.text, s, err)
		}
	}
	// Another project's lack of a cap is no mistake here.
	o := newOwner(t, "projects: {~/repos/other: {autonomy: {approve: {type: bug}}}}", "")
	if err := o.load().CheckSettings(); err != nil {
		t.Error(err)
	}
}

func TestCloseSetting(t *testing.T) {
	for _, c := range []struct{ settings, project, want string }{
		{"", "", Never},
		{"project_usd_per_day: 5", "", Never},
		{"autonomy: {close: accepted}", "", CloseAccepted}, // costs nothing, so no cap
		{"autonomy: {close: accepted}", "settings: {autonomy: {close: never}}", Never},
		{"", "settings: {autonomy: {close: accepted}}", Never},
		{"autonomy: {close: accepted}\nprojects: {~/repos/shop: {autonomy: {close: never}}}", "", Never},
	} {
		if s, err := newOwner(t, c.settings, c.project+"\n").load().SettingsNow(); err != nil || *s.Autonomy.Close != c.want {
			t.Errorf("%s / %s: %s %v", c.settings, c.project, *s.Autonomy.Close, err)
		}
	}
}

func TestApproveWarnings(t *testing.T) {
	o := newOwner(t, "project_usd_per_day: 20\nautonomy: {approve: {type: [bug, epic], labels: approved}}", "routes: [{match: {type: bug}, flow: f}, {match: {type: chore}, flow: g}]\n")
	const flow = "trigger: {type: ticket}\nsteps: {s: {shell: 'true'}}\n"
	o.write(filepath.Join(o.dir, "flows", "f.yaml"), "limits: {objective_fields: [issue], max_objective_cost_usd: 2, reserve_usd: 1}\n"+flow)
	o.write(filepath.Join(o.dir, "flows", "g.yaml"), "limits: {objective_fields: [issue], max_objective_runs: 2}\n"+flow)
	got, err := o.load().SettingWarnings()
	all := strings.Join(got, "\n")
	if err != nil || len(got) != 3 || !strings.HasSuffix(all, "max_objective_runs: f") || !strings.Contains(all, "is approved already") || !strings.Contains(all, "an epic never runs") {
		t.Fatal(all, err)
	}
	o.settings("project_usd_per_day: 20\n")
	if got, err := o.load().SettingWarnings(); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
}

const acceptFlow = `
trigger: {type: ticket}
limits: {objective_fields: [issue], max_objective_runs: 2}
start: build
steps:
  build: {agent: a, prompt: hi, next: review}
  review: {agent: r, prompt: hi, output: review, review_base: main, next: accept}
  accept: {accept: {checks: [tests], review: review}}
`

func acceptProject(t *testing.T, project, flow string) (*owner, error) {
	o := newOwner(t, "", "agents: {a: {harness: claude-code}, r: {harness: claude-code, access: read}, w: {harness: claude-code, access: read, workdir: sub}, p: {pool: [r, w]}}\nchecks: {tests: {run: 'true'}, lint: {run: 'true'}}\nroutes: [{match: {}, flow: f}]\n"+project)
	o.write(filepath.Join(o.dir, "flows", "f.yaml"), flow)
	_, err := Load(o.dir)
	return o, err
}

func TestAcceptStep(t *testing.T) {
	o, err := acceptProject(t, "", acceptFlow)
	if err != nil {
		t.Fatal(err)
	}
	p := o.load()
	st := p.Flows["f"].Step("accept")
	if st.Kind != KindAccept || len(p.StepWarnings()) != 0 || !p.ReadsCheck(p.Flows["f"], "tests") {
		t.Fatal(st.Kind, p.StepWarnings())
	}
	for _, c := range []struct{ was, is, want string }{
		{"accept: {accept: {checks: [tests], review: review}}", "accept: {accept: {review: review}}", "accept needs checks"},
		{"checks: [tests]", "checks: [tests, nope]", `unknown check "nope"`},
		{"checks: [tests]", "checks: [tests, tests]", "listed twice"},
		{"review: review}", "review: build}", "must name a step with output: review and review_base"},
		{"review: review}", "review: nope}", "must name a step"},
		{"review_base: main", "review_input: x.diff", "must name a step with output: review and review_base"},
		{"review: review}}", "review: review}, next: build}", "next doesn't go with accept"},
		{"review: review}}", "review: review}, else: build}", "else doesn't go with accept"},
		{"review: review}}", "review: review}, workdir: x}", "write it inside accept"},
		{"review: review}}", "review: review}, output: json}", "output doesn't go with accept"},
		{"review: review}}", "review: review}, shell: x}", "parallel or accept"},
		{"review: review}}", "review: review, deliver: x}}", "deliver"},
		{"review_base: main", "review_base: main, review_input: x", "one of review_input and review_base"},
		{", output: review, review_base: main", ", review_base: main", "review_base needs output: review"},
		{", review_base: main", "", "needs review_input"},
		{"{agent: r,", "{agent: p,", "the same workdir; set workdir in the step"},
		{"review: {agent: r, prompt: hi,", "review: {parallel: {worktree: true, prompt: hi, select: all, branches: [{agent: r, workdir: 'x{{.Branch.Index}}'}, {agent: r}]},", "the same workdir; set workdir inside parallel"},
	} {
		flow := strings.Replace(acceptFlow, c.was, c.is, 1)
		if flow == acceptFlow {
			t.Fatal(c.was)
		}
		if _, err := acceptProject(t, "", flow); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %s", c.is, err, c.want)
		}
	}
	for _, flow := range []string{
		strings.Replace(acceptFlow, "review: review}}", "review: review}, timeout: 5m}", 1), // of what delivers the work
		strings.Replace(acceptFlow, "{agent: r, prompt: hi,", "{agent: p, prompt: hi, workdir: same,", 1),
		strings.Replace(acceptFlow, "{agent: r, prompt: hi,", "{parallel: {prompt: hi, select: all, branches: [{agent: r}, {agent: r}]},", 1),
	} {
		if _, err := acceptProject(t, "", flow); err != nil {
			t.Error(err)
		}
	}
}

func TestAcceptLines(t *testing.T) {
	noReview := strings.Replace(acceptFlow, ", review: review}", "}", 1)
	for _, c := range []struct{ settings, project, flow, want string }{
		{"", "", acceptFlow, "every ticket waits for you (autonomy.close: never)"},
		{"autonomy: {close: accepted}", "", acceptFlow, "Mola closes a ticket by itself, once its work is accepted and is in the project's checkout"},
		{"autonomy: {close: accepted}", "", noReview, "Mola never closes a ticket, because accept has no review"},
		{"autonomy: {close: accepted}", "tickets: {stages: [build, test]}\n", acceptFlow, "moves a ticket on to its next stage by itself, and closes it after the last one"},
		{"autonomy: {close: accepted}", "tickets: {stages: [build, test]}\n", noReview, "After the last one it waits for you"},
		{"autonomy: {close: accepted}", "", strings.Replace(acceptFlow, "ticket", "manual", 1), "only reports"},
	} {
		if strings.Contains(c.flow, "manual") {
			o := newOwner(t, c.settings, "agents: {a: {harness: claude-code}, r: {harness: claude-code, access: read}}\nchecks: {tests: {run: 'true'}}\n")
			o.write(filepath.Join(o.dir, "flows", "f.yaml"), c.flow)
			if got := o.load().AcceptLines(); len(got) != 1 || !strings.Contains(got[0], c.want) {
				t.Error(got)
			}
			continue
		}
		o, err := acceptProject(t, c.project, c.flow)
		if err != nil {
			t.Fatal(err)
		}
		if c.settings != "" {
			o.settings(c.settings)
		}
		if got := o.load().AcceptLines(); len(got) != 1 || !strings.HasPrefix(got[0], "flow f: ") || !strings.Contains(got[0], c.want) {
			t.Errorf("%v, want %s", got, c.want)
		}
	}
	o := newOwner(t, "", "")
	o.write(filepath.Join(o.dir, "flows", "f.yaml"), "steps: {s: {shell: 'true'}}\n")
	if got := o.load().AcceptLines(); got != nil {
		t.Error(got)
	}
}

func TestDeliverSetting(t *testing.T) {
	for _, c := range []struct{ settings, project, want string }{
		{"", "", Never},
		{"autonomy: {close: accepted}", "", Never},
		{"", "settings: {autonomy: {deliver: merge}}", Never}, // a project can't turn it on
		{"autonomy: {deliver: pr}", "settings: {autonomy: {deliver: merge}}", DeliverPR},
		{"autonomy: {deliver: merge}", "settings: {autonomy: {deliver: pr}}", DeliverPR},
		{"autonomy: {deliver: merge}", "settings: {autonomy: {deliver: never}}", Never},
		{"autonomy: {deliver: merge}", "", DeliverMerge},
		{"autonomy: {deliver: merge}\nprojects: {~/repos/shop: {autonomy: {deliver: never}}}", "", Never},
		{"projects: {~/repos/shop: {autonomy: {deliver: pr}}}", "", DeliverPR},
	} {
		o := newOwner(t, c.settings, c.project+"\n")
		p := o.load()
		if s, err := p.SettingsNow(); err != nil || s.Autonomy.Delivers() != c.want {
			t.Errorf("%s, %s: %s, want %s, %v", c.settings, c.project, s.Autonomy.Delivers(), c.want, err)
		}
		// Never, while the file has a mistake.
		o.settings("autonomy: {deliver: often}")
		if s, err := p.SettingsNow(); err == nil || s.Autonomy.Delivers() != Never {
			t.Error(s.Autonomy.Delivers(), err)
		}
	}
	if err := newOwner(t, "autonomy: {deliver: often}", "").load().CheckSettings(); err == nil || !strings.Contains(err.Error(), "never or pr or merge") {
		t.Error(err)
	}
}

func TestAcceptLinesSayWhatIsDelivered(t *testing.T) {
	const pushes = "It merges accepted work into the default branch of origin and then updates the project's checkout. If it can't merge, it opens a pull request or leaves the work to you"
	inTree := strings.Replace(acceptFlow, "review: review}}", "review: review, workdir: '{{ .Steps.build.WinnerWorkdir }}'}}", 1)
	for _, c := range []struct{ settings, project, flow, want, delivers string }{
		{"autonomy: {deliver: merge}", "", inTree, pushes, DeliverMerge},
		{"autonomy: {deliver: merge}", "tickets: {stages: [build, test]}\n", inTree, pushes + ". That is only after the last stage", DeliverMerge},
		{"autonomy: {deliver: pr}", "", inTree, "For accepted work it opens a pull request, for you to merge and pull", DeliverPR},
		{"autonomy: {deliver: merge}", "", acceptFlow, "It pushes nothing, because accept has no workdir", Never},
		{"autonomy: {deliver: merge}", "", strings.Replace(inTree, "review: review, ", "", 1), "It pushes nothing, because accept has no review", Never},
	} {
		o, err := acceptProject(t, c.project, c.flow)
		if err != nil {
			t.Fatal(err)
		}
		o.settings(c.settings)
		p := o.load()
		if got := p.AcceptLines(); len(got) != 1 || !strings.HasSuffix(got[0], c.want) && !strings.Contains(got[0], c.want+",") {
			t.Errorf("%v, want %s", got, c.want)
		}
		if got := p.Delivers(); got != c.delivers {
			t.Errorf("%s, want %s", got, c.delivers)
		}
	}
}

func TestNextStageErrors(t *testing.T) {
	staged := &Tickets{Stages: []string{"build", "test"}}
	if _, _, err := new(Tickets).NextStage(nil); !errors.Is(err, ErrNoStages) {
		t.Error(err)
	}
	if _, _, err := staged.NextStage([]string{"stage:test"}); !errors.Is(err, ErrLastStage) || !strings.HasPrefix(err.Error(), "test is the last stage") {
		t.Error(err)
	}
	for _, labels := range [][]string{{"stage:nope"}, {"stage:build", "stage:test"}} {
		if _, _, err := staged.NextStage(labels); err == nil || errors.Is(err, ErrLastStage) || errors.Is(err, ErrNoStages) {
			t.Error(labels, err)
		}
	}
}

func TestReviewDir(t *testing.T) {
	o, err := acceptProject(t, "", strings.Replace(acceptFlow, "agent: r,", "agent: w,", 1))
	if err != nil {
		t.Fatal(err)
	}
	p := o.load()
	if got := fmt.Sprint(p.ReviewDir(p.Flows["f"].Step("review"))); got != "sub" {
		t.Error(got)
	}
	if _, err := os.Stat(o.file()); err == nil {
		t.Error("something wrote a settings.yaml")
	}
}
