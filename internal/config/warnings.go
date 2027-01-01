package config

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mlloyd5/mola/internal/bandit"
	"github.com/mlloyd5/mola/internal/harness"
)

// StepWarnings lists keys that a step's kind ignores. Those that it refuses
// never get here.
func (p *Project) StepWarnings() []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(p.Flows)) {
		for _, st := range p.Flows[name].Steps {
			for _, k := range []struct {
				key   string
				set   bool
				kinds []string // that use it
			}{
				{"workdir", st.Workdir != "", []string{KindPrompt}},
				{"goal", st.Goal != "", []string{KindScore}},
				{"minimize", st.Minimize, []string{KindScore}},
				{"patience", st.Patience != 0, []string{KindScore}},
				{"next", st.Next != "", []string{KindPrompt, KindShell, KindParallel}},
				{"then", st.Then != "", []string{KindGate, KindScore}},
				{"else", st.Else != "", []string{KindGate, KindScore, KindParallel}},
				{"regress", st.Regress != "", []string{KindScore}},
				{"plateau", st.Plateau != "", []string{KindScore}},
			} {
				if !k.set || slices.Contains(k.kinds, st.Kind) {
					continue
				}
				why := fmt.Sprintf("only in a %s step", strings.Join(k.kinds, " or "))
				switch {
				case st.Kind == KindParallel && (k.key == "workdir" || k.key == "minimize"):
					why = "write it inside parallel"
				case k.key == "workdir":
					why = "its command runs in the project directory"
				case k.key == "next":
					why = "it goes where then and else say"
				}
				out = append(out, fmt.Sprintf("%s: step %s: %s has no effect in a %s step; %s", name, st.ID, k.key, st.Kind, why))
			}
		}
	}
	return out
}

// RetryWarnings lists flows whose max_steps would end a run before its hooks
// have used their retries, even on the shortest way through the flow.
func (p *Project) RetryWarnings() []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(p.Flows)) {
		fl := p.Flows[name]
		retries := p.hookRetries(fl)
		if len(retries) == 0 {
			continue
		}
		need, through := fl.shortestRun(fl.Start, retries), ""
		for _, id := range slices.Sorted(maps.Keys(retries)) {
			// Only its own retries: a step that a run passes twice has them once.
			if n := fl.shortestRun(id, map[string]int{id: retries[id]}); n > need {
				need, through = n, " through step "+id
			}
		}
		if need > fl.Limits.MaxSteps {
			out = append(out, fmt.Sprintf("%s: max_steps %d leaves no room for all retries: the shortest run%s takes %d steps if its hooks use them; set at least %[4]d", name, fl.Limits.MaxSteps, through, need))
		}
	}
	return out
}

// hookRetries counts how often the hooks of each step can send it back.
func (p *Project) hookRetries(fl *Flow) map[string]int {
	retries := map[string]int{}
	for _, plan := range p.HookPlans(fl) {
		st, n := fl.Step(plan.Step), 0
		if st.Kind != KindPrompt {
			continue // no hook repeats a parallel step
		}
		for _, h := range plan.Hooks {
			n += h.Retries
		}
		if st.MaxVisits > 0 {
			n = min(n, st.MaxVisits-1)
		}
		if n > retries[st.ID] { // for a pool, the member with the most
			retries[st.ID] = n
		}
	}
	return retries
}

// shortestRun counts the steps of the shortest run that goes through a step
// and doesn't fail, with these retries. It is 0 if there is none.
func (f *Flow) shortestRun(through string, retries map[string]int) int {
	visits := func(id string) int {
		if f.byID[id] == nil { // done or fail
			return 0
		}
		return 1 + retries[id]
	}
	before, reached := f.fewest(f.Start, visits, (*Step).targets)[through]
	after, ends := f.fewest(through, visits, (*Step).targets)[Done]
	if !reached || !ends {
		return 0
	}
	return before + after - visits(through)
}

// fewest counts the steps of the shortest way from a step to each one that the
// run can get to, with both. visits says how much a step counts, or a negative
// number for one that the way must not go through, and ways where each one leads.
func (f *Flow) fewest(from string, visits func(id string) int, ways func(*Step) []string) map[string]int {
	out := map[string]int{}
	if n := visits(from); n >= 0 {
		out[from] = n
	}
	for again := true; again; {
		again = false
		for _, st := range f.Steps {
			n, reached := out[st.ID]
			for _, next := range ways(st) {
				more := visits(next)
				if old, ok := out[next]; !reached || more < 0 || ok && old <= n+more {
					continue
				}
				out[next], again = n+more, true
			}
		}
	}
	return out
}

// targets lists where the run can go after a step, with Done for its end.
func (st *Step) targets() []string {
	switch st.Kind {
	case KindGate:
		return []string{st.Then, st.Else}
	case KindScore:
		out := []string{st.Then, st.Else}
		if st.Regress != "" {
			out = append(out, st.Regress)
		}
		if st.Patience > 0 {
			out = append(out, cmp.Or(st.Plateau, Done))
		}
		return out
	case KindAccept:
		return []string{Done}
	case KindParallel:
		if st.Else != "" {
			return []string{cmp.Or(st.Next, Done), st.Else}
		}
	}
	return []string{cmp.Or(st.Next, Done)}
}

// ways is targets, and the fix of a review, where the run goes only if the owner's
// settings allow it.
func (st *Step) ways() []string {
	if st.Fix != "" {
		return append(st.targets(), st.Fix)
	}
	return st.targets()
}

// PoolWarnings lists settings with which a pool can't learn what it seems to.
func (p *Project) PoolWarnings() []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(p.Agents)) {
		a := p.Agents[name]
		if !a.IsPool() {
			continue
		}
		warn := func(format string, args ...any) {
			out = append(out, "agent "+name+": "+fmt.Sprintf(format, args...))
		}
		if a.PoolStrategy() != bandit.Epsilon {
			if a.Epsilon > 0 {
				warn("epsilon has no effect with strategy %s; set strategy: epsilon, or remove it", a.PoolStrategy())
			}
		} else if written, _ := p.written.Agents[name].(map[string]any); written["epsilon"] == nil {
			warn("strategy epsilon without epsilon only picks the member with the best mean after min_pulls and never explores; set epsilon, such as 0.1")
		}
		if a.RewardObjective != "" {
			if flows := p.flowsWithPool(name); len(flows) > 0 && !slices.ContainsFunc(flows, func(fl *Flow) bool {
				st := fl.Step(a.RewardObjective)
				return st != nil && st.Kind == KindScore
			}) {
				warn("reward_objective %s is no score step of a flow that uses the pool, so its runs never give a result; name one", a.RewardObjective)
			}
		}
		if a.CostWeight > 0 {
			for _, m := range a.Pool {
				member := p.Agents[m]
				if !p.Unpriced(member) {
					continue
				}
				fix := "remove cost_weight or this member"
				if p.CostSource(member) == harness.CostPriced {
					fix = priceFix(member)
				}
				warn("cost_weight needs the cost of each call, and %s doesn't report what %s costs, so its calls never give a result; %s", member.Harness, m, fix)
			}
		}
	}
	return out
}

// flowsWithPool lists the flows where a pool gets its reward from a score step.
func (p *Project) flowsWithPool(name string) []*Flow {
	var out []*Flow
	for _, fl := range p.Flows {
		if slices.ContainsFunc(fl.Steps, func(st *Step) bool {
			return st.Agent == name || st.Parallel != nil && st.Parallel.Judge == name
		}) {
			out = append(out, fl)
		}
	}
	return out
}

// TriggerWarnings lists scripts that a trigger's command runs and that aren't
// there. It says nothing where that would be a guess: after a cd to a directory
// that isn't in the project, for a name from a variable, and for a script that
// the command mentions more than once, since it may test for it or write it.
func (p *Project) TriggerWarnings() []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(p.Flows)) {
		t := p.Flows[name].Trigger
		if t.Type != "script" {
			continue
		}
		for _, w := range p.follow(t.Command) {
			if w.dir && !number.MatchString(w.text) && !isDir(p.locate(w.text)) {
				break
			}
			if !w.runs || w.led || !fileLike(w.text) || !relative(w.text) || strings.ContainsAny(w.text, "$`*?[]{}~") {
				continue
			}
			dir := filepath.Dir(w.text)
			if strings.Count(t.Command, w.text) > 1 || dir != "." && slices.Contains(strings.Fields(t.Command), dir) {
				continue
			}
			if _, err := os.Stat(filepath.Join(p.Dir, w.text)); err != nil {
				out = append(out, fmt.Sprintf("%s: trigger: %s doesn't exist or can't be read", name, w.text))
			}
		}
	}
	return out
}
