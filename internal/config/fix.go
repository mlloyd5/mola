package config

import (
	"fmt"
	"maps"
	"slices"

	"github.com/mlloyd5/mola/internal/harness"
)

// checkFixes validates the fix of each review: the step that the run goes to,
// once, if autonomy.findings allows it and the review found something.
func (f *Flow) checkFixes() error {
	for _, st := range f.Steps {
		if st.Fix == "" {
			continue
		}
		to := f.byID[st.Fix]
		if to == nil {
			return fmt.Errorf("step %s: fix points to unknown step %q", st.ID, st.Fix)
		}
		if to.Kind != KindPrompt || to.Output == OutputReview {
			return fmt.Errorf("step %s: fix: %s must be a prompt step, where an agent can work on the findings", st.ID, st.Fix)
		}
		if _, back := f.fewest(st.Fix, one)[st.ID]; !back {
			return fmt.Errorf("step %s: fix: no way leads from step %s back to %s, so nobody would review the fix; set its next", st.ID, st.Fix, st.ID)
		}
	}
	return nil
}

func one(id string) int {
	if id == Done || id == Fail {
		return 0
	}
	return 1
}

// FixWarnings lists reviews whose fix can never run, or that a run can't come
// back to after it.
func (p *Project) FixWarnings() []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(p.Flows)) {
		fl := p.Flows[name]
		for _, st := range fl.Steps {
			if st.Fix == "" {
				continue
			}
			warn := func(format string, args ...any) {
				out = append(out, fmt.Sprintf("%s: step %s: ", name, st.ID)+fmt.Sprintf(format, args...))
			}
			// always reports whether every way between two steps goes through one.
			always := func(from, to, through string) bool {
				_, around := fl.fewest(from, func(id string) int {
					if id == through {
						return -1
					}
					return one(id)
				})[to]
				return !around
			}
			first, reached := fl.fewest(fl.Start, one)[st.ID]
			if !reached {
				continue
			}
			if always(fl.Start, st.ID, st.Fix) {
				warn("fix: %s has no effect, because the run always comes through step %[1]s before this one, and a fix runs only if its step hasn't yet; add a prompt step of its own for the fix", st.Fix)
				continue
			}
			for _, again := range fl.Steps {
				if again.MaxVisits == 1 && always(fl.Start, st.ID, again.ID) && always(st.Fix, st.ID, again.ID) {
					warn("max_visits 1 of step %s leaves no room for the fix, after which the run comes there again; set at least 2", again.ID)
				}
			}
			after, ends := fl.fewest(st.ID, one)[Done]
			// The review counts at the end of the first two parts and the start of the last.
			need := first + fl.fewest(st.Fix, one)[st.ID] + after - 1
			if limit := fl.Limits.MaxSteps; ends && need > limit {
				warn("max_steps %d leaves no room for the fix: the shortest run with it takes %d steps; set at least %[2]d", limit, need)
			}
		}
	}
	return out
}

// notRetried warns about agents in worktrees for which autonomy.violations: retry
// has no effect. Without access: edit Mola doesn't compare the project's own
// checkout, so it can't tell that nothing outside the worktree changed.
func (p *Project) notRetried() []string {
	var out []string
	for _, u := range p.Uses() {
		if a := p.Agents[u.Agent]; !u.Worktree || u.Review || !a.Checked() || a.Access == harness.AccessEdit {
			continue
		}
		w := fmt.Sprintf("%s: step %s: autonomy.violations: retry has no effect for agent %s, because it doesn't have access: edit", u.Flow, u.Step, u.Agent)
		if !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}
