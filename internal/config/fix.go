package config

import (
	"fmt"
	"maps"
	"slices"

	"github.com/mlloyd5/mola/internal/harness"
	"github.com/mlloyd5/mola/internal/workspace"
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
		if _, back := f.fewest(st.Fix, one, (*Step).targets)[st.ID]; !back {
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

// maxOnce is how many steps the search for the shortest run can tell apart. Each
// one more takes it almost three times as long: 10 take a second, 20 hours.
const maxOnce = 10

// FixWarnings lists reviews whose fix can never run, and limits that end a run
// before a fix is reviewed.
func (p *Project) FixWarnings() []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(p.Flows)) {
		fl := p.Flows[name]
		r := rounds{flow: fl, retries: p.hookRetries(fl)}
		anywhere := fl.fewest(fl.Start, one, (*Step).ways)
		usual := fl.fewest(fl.Start, one, (*Step).targets)
		for _, st := range fl.Steps {
			if st.Fix != "" {
				r.once = append(r.once, st.Fix)
			}
			if usual[st.ID] == 0 && r.retries[st.ID] > 0 { // RetryWarnings has the others
				r.once = append(r.once, st.ID)
			}
		}
		slices.Sort(r.once) // several reviews can name a step, and it can have retries too
		r.once = slices.Compact(r.once)
		warn := func(st *Step, format string, args ...any) {
			out = append(out, fmt.Sprintf("%s: step %s: ", name, st.ID)+fmt.Sprintf(format, args...))
		}
		for _, st := range fl.Steps {
			if st.Fix == "" || anywhere[st.ID] == 0 {
				continue
			}
			around := fl.fewest(fl.Start, func(id string) int {
				if id == st.Fix {
					return -1
				}
				return one(id)
			}, (*Step).ways)
			if around[st.ID] == 0 {
				warn(st, "fix: %s has no effect, because the run always comes through step %[1]s before this one, and a fix runs only if its step hasn't yet; add a prompt step of its own for the fix", st.Fix)
			}
		}
		if len(r.once) > maxOnce {
			out = append(out, fmt.Sprintf("%s: can't tell whether max_steps and max_visits leave room for the fixes, because more than %d steps are fixes or run only after one; the run itself still keeps these limits", name, maxOnce))
			continue
		}
		if st, need := r.most(one); need > fl.Limits.MaxSteps {
			warn(st, "max_steps %d leaves no room for the fix: the shortest run takes %d steps if the reviews find something; set at least %[2]d", fl.Limits.MaxSteps, need)
		}
		for _, again := range fl.Steps {
			if again.MaxVisits == 0 {
				continue
			}
			st, need := r.most(func(id string) int {
				if id == again.ID {
					return 1
				}
				return 0
			})
			if need > again.MaxVisits {
				warn(st, "max_visits %d of step %s leaves no room for the fix: the run comes there %d times if the reviews find something; set at least %[3]d", again.MaxVisits, again.ID, need)
			}
		}
	}
	return out
}

// rounds counts what the fix rounds of a flow take.
type rounds struct {
	flow    *Flow
	retries map[string]int // of each step's hooks
	once    []string       // steps whose first visit is different: fixes, and those with retries
}

// most returns the review whose round takes the most, and how much the run then
// counts. It looks at each review alone, and at all of them finding something.
func (r rounds) most(count func(id string) int) (most *Step, need int) {
	for _, st := range r.flow.Steps {
		if st.Fix == "" {
			continue
		}
		for _, all := range []bool{false, true} {
			if n := r.fewest(st, all, count); n > need {
				most, need = st, n
			}
		}
	}
	return most, need
}

// fewest counts the shortest run in which this review leads to its fix, and with
// all, every other one too. It is 0 if there is none. The run ends well or, if it
// never can, when it is back at the review.
func (r rounds) fewest(review *Step, all bool, count func(id string) int) int {
	type point struct {
		step       string
		ran        uint64 // which of once
		sent, back bool   // from the review to its fix, and back at the review
	}
	best := map[point]int{}
	var todo []point
	visit := func(p point, id string, n int) {
		more := count(id)
		if i := slices.Index(r.once, id); i >= 0 && p.ran>>i&1 == 0 {
			p.ran |= 1 << i
			more *= 1 + r.retries[id]
		}
		p.step, p.back = id, p.back || p.sent && id == review.ID
		if old, ok := best[p]; !ok || n+more < old {
			best[p] = n + more
			todo = append(todo, p)
		}
	}
	visit(point{}, r.flow.Start, 0)
	for ; len(todo) > 0; todo = todo[1:] {
		p := todo[0]
		st, n := r.flow.byID[p.step], best[p]
		if st == nil { // done or fail
			continue
		}
		if st.Fix != "" && (all || st == review) && p.ran>>slices.Index(r.once, st.Fix)&1 == 0 {
			p.sent = p.sent || st == review
			visit(p, st.Fix, n)
			continue
		}
		for _, next := range st.targets() {
			visit(p, next, n)
		}
	}
	for _, end := range []string{Done, review.ID} {
		var found []int
		for p, n := range best {
			if p.back && p.step == end {
				found = append(found, n)
			}
		}
		if len(found) > 0 {
			return slices.Min(found)
		}
	}
	return 0
}

// notRetried warns about agents in worktrees for which autonomy.violations: retry
// has no effect, because Mola can't tell that nothing outside the worktree changed.
// Without access: edit it doesn't compare the project's own checkout, and it never
// compares another one that a worktree comes from.
func (p *Project) notRetried() []string {
	var out []string
	top := workspace.Top(p.Dir)
	for _, u := range p.Uses() {
		a := p.Agents[u.Agent]
		if !u.Worktree || u.Review || !a.Checked() {
			continue
		}
		why := ""
		for _, repo := range p.writable(p.Flows[u.Flow].Step(u.Step).Parallel.Repos) {
			if workspace.Top(p.Repos[repo].Path) != top {
				why = fmt.Sprintf("because Mola doesn't compare the checkout of repo %s, where its worktree comes from", repo)
			}
		}
		if u.Dir != "" && workspace.Top(u.Dir) != top {
			why = "because its workdir is in another checkout than the project, which Mola doesn't compare"
		}
		if a.Access != harness.AccessEdit {
			why = "because it doesn't have access: edit"
		}
		w := fmt.Sprintf("%s: step %s: autonomy.violations: retry has no effect for agent %s, %s", u.Flow, u.Step, u.Agent, why)
		if why != "" && !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}
