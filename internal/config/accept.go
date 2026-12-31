package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// KindAccept checks the committed work of a run and says whether it can be
// accepted. It is the last step of its path.
const KindAccept = "accept"

// Accept configures an accept step.
type Accept struct {
	Checks  []string `yaml:"checks"`  // names from checks:, at least one
	Review  string   `yaml:"review"`  // a step with output: review and review_base
	Workdir string   `yaml:"workdir"` // template; default: the project directory
}

func (p *Project) validateAccept(fl *Flow, st *Step) error {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("step "+st.ID+": "+format, args...)
	}
	for _, k := range []struct {
		key string
		set bool
		why string
	}{
		{"next", st.Next != "", "accept is the last step of its path"},
		{"then", st.Then != "", "accept is the last step of its path"},
		{"else", st.Else != "", "accept is the last step of its path; work that isn't accepted waits for you"},
		{"workdir", st.Workdir != "", "write it inside accept"},
		{"output", st.Output != "", "an accept step writes its own JSON"},
	} {
		if k.set {
			return fail("%s doesn't go with accept: %s", k.key, k.why)
		}
	}
	a := st.Accept
	if len(a.Checks) == 0 {
		return fail("accept needs checks: at least one name from checks in mola.yaml")
	}
	for i, name := range a.Checks {
		if _, ok := p.Checks[name]; !ok {
			return fail("accept: unknown check %q", name)
		}
		if slices.Contains(a.Checks[:i], name) {
			return fail("accept: check %s is listed twice", name)
		}
	}
	if a.Review == "" {
		return nil
	}
	if r := fl.byID[a.Review]; r == nil || r.Output != OutputReview || r.ReviewBase == "" {
		return fail("accept: review must name a step with output: review and review_base, not %q", a.Review)
	}
	return nil
}

// acceptStep returns the flow's first accept step, or nil. If there are more,
// one with a review comes first, since only that can close a ticket.
func (f *Flow) acceptStep() *Step {
	var out *Step
	for _, st := range f.Steps {
		if st.Kind == KindAccept && (out == nil || out.Accept.Review == "" && st.Accept.Review != "") {
			out = st
		}
	}
	return out
}

// AcceptLines says for each flow with an accept step what happens to its
// tickets.
func (p *Project) AcceptLines() []string {
	s, _ := p.SettingsNow()
	closes := s.Autonomy.Close != nil && *s.Autonomy.Close == CloseAccepted
	delivers := s.Autonomy.Delivers()
	var out []string
	for _, name := range slices.Sorted(maps.Keys(p.Flows)) {
		fl := p.Flows[name]
		st := fl.acceptStep()
		if st == nil {
			continue
		}
		what := ""
		switch staged := len(p.Tickets.Stages) > 0; {
		case fl.Trigger.Type != TriggerTicket:
			what = "it takes no tickets, so its accept step only reports"
			if delivers != Never {
				what = "it takes no tickets, so its accept step closes none"
			}
		case !closes:
			what = "Mola checks the work and reports; every ticket waits for you (" + closeKey + ": never)"
		case staged && st.Accept.Review != "":
			what = "Mola moves a ticket on to its next stage by itself, and closes it after the last one, once its work is accepted and is in the project's checkout"
		case staged:
			what = "Mola moves a ticket on to its next stage by itself, once its work is accepted and is in the project's checkout. After the last one it waits for you, because accept has no review"
		case st.Accept.Review != "":
			what = "Mola closes a ticket by itself, once its work is accepted and is in the project's checkout"
		default:
			what = "Mola never closes a ticket, because accept has no review; every ticket waits for you"
		}
		if delivers != Never {
			why := st.Accept.StaysHere()
			switch {
			case why != "":
				what += ". It pushes nothing, because " + why
			case delivers == DeliverPR:
				what += ". For accepted work it opens a pull request, for you to merge and pull"
			default:
				what += ". It merges accepted work into the default branch of origin and then updates the project's checkout. If it can't merge, it opens a pull request or leaves the work to you"
			}
			if why == "" && fl.Trigger.Type == TriggerTicket && len(p.Tickets.Stages) > 0 {
				what += ". That is only after the last stage"
			}
		}
		out = append(out, "flow "+name+": "+what)
	}
	return out
}

// StaysHere says why no work of an accept step can ever be delivered, or "".
func (a *Accept) StaysHere() string {
	switch {
	case a.Review == "":
		return "accept has no review"
	case a.Workdir == "":
		return "accept has no workdir, and only work from a worktree of the run can leave your computer"
	}
	return ""
}

// Delivers returns what the settings let the flows do with accepted work, or
// Never if no flow can do that.
func (p *Project) Delivers() string {
	s, _ := p.SettingsNow()
	for _, fl := range p.Flows {
		if st := fl.acceptStep(); st != nil && st.Accept.StaysHere() == "" {
			return s.Autonomy.Delivers()
		}
	}
	return Never
}

// checkReviewBase refuses reviewers in several directories: Mola writes one
// diff for all of them.
func (p *Project) checkReviewBase(st *Step) error {
	dirs := p.reviewDirs(st)
	if len(dirs) > 1 || strings.Contains(dirs[0], ".Branch") {
		where := "in the step"
		if st.Parallel != nil {
			where = "inside parallel, and in none of its branches"
		}
		return fmt.Errorf("step %s: with review_base all reviewers need the same workdir; set workdir %s", st.ID, where)
	}
	return nil
}

// ReviewDir is the template of the directory whose commits a step with
// review_base reviews, empty for the project directory.
func (p *Project) ReviewDir(st *Step) string { return p.reviewDirs(st)[0] }

func (p *Project) reviewDirs(st *Step) []string {
	branches := []Branch{{Agent: st.Agent, Workdir: st.Workdir}}
	if st.Parallel != nil {
		branches = st.Parallel.Resolved()
	}
	var out []string
	for _, b := range branches {
		for _, m := range p.members(b.Agent) {
			dir := b.Workdir
			if dir == "" {
				dir = p.Agents[m].Workdir
			}
			if !slices.Contains(out, dir) {
				out = append(out, dir)
			}
		}
	}
	return out
}
