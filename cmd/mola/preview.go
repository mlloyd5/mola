package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
)

// preview describes what one run of flow does: its limits, then a line for
// each step with who does it. The lines are safe to print.
func preview(p *config.Project, flow string) []string {
	fl := p.Flows[flow]
	if fl == nil {
		return nil
	}
	lines := []string{fmt.Sprintf("%s: %s, %s", flow, plural(len(fl.Steps), "step"), limitText(fl.Limits))}
	width := 0
	for _, st := range fl.Steps {
		width = max(width, len([]rune(displayName(st.ID))))
	}
	scan := p.Secrets()
	for _, st := range fl.Steps {
		for i, what := range stepText(p, st) {
			id := displayName(st.ID)
			if i > 0 {
				id = ""
			}
			lines = append(lines, fmt.Sprintf("  %-*s  %s", width, id, displayName(scan.Redact(what))))
		}
		for _, what := range hookText(p, fl, st.ID) {
			lines = append(lines, fmt.Sprintf("  %-*s    %s", width, "", displayName(scan.Redact(what))))
		}
	}
	return lines
}

// hookText is what runs around the calls of one step, a line for each agent
// unless they all have the same hooks.
func hookText(p *config.Project, fl *config.Flow, step string) []string {
	var out, who []string
	for _, plan := range p.HookPlans(fl) {
		if plan.Step != step {
			continue
		}
		var hooks []string
		for _, h := range plan.Hooks {
			text := h.On + " " + h.Name
			if h.Retries > 0 {
				text += fmt.Sprintf(" (retries %d)", h.Retries)
			}
			hooks = append(hooks, text)
		}
		out, who = append(out, cmp.Or(strings.Join(hooks, ", "), "none")), append(who, plan.Agent)
	}
	if all := slices.Compact(slices.Clone(out)); len(all) < 2 {
		if len(all) == 0 || all[0] == "none" {
			return nil
		}
		return []string{"hooks: " + all[0]}
	}
	for i, name := range who {
		out[i] = "hooks for " + name + ": " + out[i]
	}
	return out
}

func limitText(l config.Limits) string {
	var stops, most []string
	if l.MaxCostUSD > 0 {
		stops = append(stops, fmt.Sprintf("$%.2f", l.MaxCostUSD))
	}
	if l.MaxDuration > 0 {
		stops = append(stops, shortDuration(l.MaxDuration.D()))
	}
	if l.MaxSteps > 0 {
		stops = append(stops, plural(l.MaxSteps, "step visit"))
	}
	text := "no limits on a run"
	if len(stops) > 0 {
		text = "a run stops at " + strings.Join(stops, " or ")
	}
	if l.MaxCostUSD == 0 && len(stops) > 0 {
		text += " (no cost limit)"
	}
	if l.MaxObjectiveRuns > 0 {
		most = append(most, plural(l.MaxObjectiveRuns, "run"))
	}
	if l.MaxObjectiveCost > 0 {
		most = append(most, fmt.Sprintf("$%.2f", l.MaxObjectiveCost))
	}
	if len(most) > 0 {
		text += ", at most " + strings.Join(most, " and ") + " for the same " + displayName(strings.Join(l.ObjectiveFields, " and "))
	}
	return text
}

// stepText is who or what does a step, a line for each kind of agent.
func stepText(p *config.Project, st *config.Step) []string {
	command := func(kind, text string) []string {
		return []string{fmt.Sprintf("%s: %s (%s)", kind, truncate(strings.Join(strings.Fields(text), " "), 60), shortDuration(engine.StepTimeout(st, config.Agent{})))}
	}
	switch {
	case st.Output == config.OutputReview:
		what := st.ReviewInput
		if st.ReviewBase != "" {
			what = "the commits since " + st.ReviewBase
		}
		out := []string{"review of " + truncate(strings.Join(strings.Fields(what), " "), 60) + ", by:"}
		same := *st
		same.Output = ""
		for _, line := range stepText(p, &same) {
			out = append(out, "  "+line)
		}
		return out
	case st.Parallel != nil:
		return parallelText(p, st)
	case st.Agent != "":
		return agentText(p, st, st.Agent, "")
	case st.Shell != "":
		return command("shell", st.Shell)
	case st.Gate != "":
		return command("gate", st.Gate)
	case st.Accept != nil:
		text := "accept: checks " + strings.Join(st.Accept.Checks, ", ") + " and the ticket's own"
		if st.Accept.Review != "" {
			text += ", and the review of step " + st.Accept.Review
		}
		if s, _ := p.SettingsNow(); s.Autonomy.Delivers() != config.Never && st.Accept.StaysHere() == "" {
			text += "; then your settings let it deliver the work (" + s.Autonomy.Delivers() + ")"
		}
		return []string{text}
	}
	return command("score", st.Score)
}

// parallelText counts the branches of each agent.
func parallelText(p *config.Project, st *config.Step) []string {
	var names []string
	count := map[string]int{}
	pa := st.Parallel
	for _, b := range pa.Resolved() {
		if count[b.Agent]++; count[b.Agent] == 1 {
			names = append(names, b.Agent)
		}
	}
	total := len(pa.Resolved())
	how := fmt.Sprintf("%d at once", total)
	if pa.Concurrency > 0 && pa.Concurrency < total {
		how = fmt.Sprintf("%d branches, %d at once", total, pa.Concurrency)
	}
	var out []string
	if len(names) == 1 {
		out = agentText(p, st, names[0], how+", ")
	} else {
		out = []string{how + ":"}
		for _, name := range names {
			times := "  "
			if count[name] > 1 {
				times = fmt.Sprintf("  %d × ", count[name])
			}
			out = append(out, agentText(p, st, name, times)...)
		}
	}
	if pa.Judge != "" {
		out = append(out, agentText(p, st, pa.Judge, "judge, ")...)
	}
	return out
}

func agentText(p *config.Project, st *config.Step, name, before string) []string {
	a := p.Agents[name]
	if a.IsPool() {
		out := []string{fmt.Sprintf("%sagent %s, one of:", before, name)}
		for _, arm := range a.Pool {
			out = append(out, "  "+agentText(p, st, arm, "")[0])
		}
		return out
	}
	model, may := a.Model, "access "+a.Access
	if a.Access == "" {
		may = "access not limited"
	}
	_, custom := p.Harnesses[a.Harness]
	switch {
	case a.Harness == "echo" && !custom:
		model, may = "no model call", ""
	case model == "":
		model = "its default model"
	}
	parts := []string{a.Harness, model}
	if may != "" {
		parts = append(parts, may)
	}
	if t := a.Limits.Turns; t != nil {
		parts = append(parts, plural(*t, "turn"))
	}
	if c := a.Limits.USD; c != nil {
		parts = append(parts, fmt.Sprintf("$%g a call", *c))
	}
	if may != "" && p.Unpriced(a) {
		parts = append(parts, "cost not known")
	}
	return []string{fmt.Sprintf("%sagent %s: %s (%s)", before, name, strings.Join(parts, ", "), shortDuration(engine.StepTimeout(st, a)))}
}
