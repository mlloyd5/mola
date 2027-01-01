package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/harness"
	"github.com/mlloyd5/mola/internal/secret"
	"github.com/mlloyd5/mola/internal/trigger"
	"github.com/mlloyd5/mola/internal/workspace"
)

// cmdAgents prints what each agent may do, and who sees to it: its CLI, Mola
// afterwards, or nobody.
func cmdAgents(ctx context.Context, p *config.Project, scan *secret.Scanner, args []string, out io.Writer) error {
	names, err := plainArgs(args, 0, len(args), "agents [name...]")
	if err != nil {
		return err
	}
	for _, name := range names {
		if _, ok := p.Agents[name]; !ok {
			return fmt.Errorf("unknown agent %q; mola agents lists them", name)
		}
	}
	if len(names) == 0 {
		names = slices.Sorted(maps.Keys(p.Agents))
	}
	versions := map[string]string{}
	for i, name := range names {
		if i > 0 {
			fmt.Fprintln(out)
		}
		fmt.Fprintln(out, displayName(name))
		lines := agentLines(p, name)
		if q := qualifiedLine(ctx, p, name, versions); q != "" {
			lines = append(lines, q)
		}
		for _, line := range lines {
			fmt.Fprintln(out, "  "+displayName(scan.Redact(line)))
		}
	}
	return nil
}

// qualifiedLine compares the version that passed mola doctor -live with the
// installed one. It is empty for a harness without live checks, and the CLI is
// asked for its version only if there is something to compare. versions keeps
// the answers, because agents share CLIs and one that hangs takes a while.
func qualifiedLine(ctx context.Context, p *config.Project, name string, versions map[string]string) string {
	a := p.Agents[name]
	cli, _ := harness.CLIOf(a.Harness)
	if p.Custom(a) || !cli.Live {
		return ""
	}
	q, err := readQualification(p, a.Harness)
	if err != nil {
		return label("qualified", "unknown: "+err.Error())
	}
	now := ""
	if q != nil {
		env, unset := agentCLIEnv(a)
		key := fmt.Sprintf("%q", []any{a.Harness, env, unset})
		if _, ok := versions[key]; !ok {
			versions[key], _ = cli.Version(ctx, env, unset) // unknown says enough
		}
		now = versions[key]
	}
	text := qualified(q, now)
	if q == nil && cli.Untried != "" {
		text += ". This adapter follows " + cli.Untried + "'s documentation and has never run with the real CLI"
	}
	return label("qualified", text)
}

// sendsTo names the company that gets the agent's code and prompts.
func sendsTo(p *config.Project, a config.Agent) string {
	switch v := p.Vendor(a); {
	case v != "":
		if by := harness.Redirect(a.Harness, a.Args, a.Env); by != "" {
			return "unknown vendor; " + by + " can choose another one than " + v
		}
		return v
	case a.Harness == "echo" && !p.Custom(a):
		return "nobody; it calls no model"
	}
	return "unknown vendor; it depends on how the command is set up"
}

// costLine is empty if the CLI reports the cost itself.
func costLine(p *config.Project, a config.Agent) string {
	switch {
	case p.Price(a) != nil:
		return "estimated from its tokens and prices in mola.yaml"
	case p.Unpriced(a):
		return "unknown, so max_cost_usd counts it as $0"
	}
	return ""
}

// agentLines describes one agent, a label and its value per line.
func agentLines(p *config.Project, name string) []string {
	a := p.Agents[name]
	if a.IsPool() {
		return []string{label("pool of", strings.Join(a.Pool, ", ")+" ("+a.PoolStrategy()+")")}
	}
	model := a.Model
	if model == "" {
		model = "the CLI's default model"
	}
	lines := []string{label("runs", a.Harness+", "+model)}
	access := a.Access
	if access == "" {
		access = "not set, so the CLI's defaults and args decide"
	}
	lines = append(lines, label("access", access))
	if len(a.Commands) > 0 {
		lines = append(lines, label("commands", strings.Join(a.Commands, ", ")))
	}
	lines = append(lines, label("per call", perCall(a)))
	if a.Memory != "" {
		lines = append(lines, label("memory", a.Memory))
	}
	lines = append(lines, label("sends to", sendsTo(p, a)))
	if cost := costLine(p, a); cost != "" {
		lines = append(lines, label("cost", cost))
	}
	h, err := p.Harness(a.Harness)
	limiter, _ := h.(harness.Limiter)
	if err == nil && limiter != nil {
		if flags := limiter.Flags(a.ForHarness()); len(flags) > 0 {
			lines = append(lines, label("CLI gets", quoteArgs(flags)))
		}
	}
	if len(a.Args) > 0 {
		lines = append(lines, label("your args", quoteArgs(a.Args)+" (set by you, not checked)"))
	}
	if a.Access != "" {
		keys := "other vendors' credentials"
		if len(a.EnvPass) > 0 {
			keys += ", except " + strings.Join(a.EnvPass, ", ")
		}
		lines = append(lines, label("hidden", keys))
	}
	for _, c := range agentChecks(a) {
		lines = append(lines, label("Mola checks", c))
	}
	for _, g := range agentGaps(a, limiter) {
		lines = append(lines, label("not enforced", g))
	}
	return lines
}

func label(name, value string) string { return fmt.Sprintf("%-13s %s", name, value) }

func perCall(a config.Agent) string {
	var parts []string
	if t := a.Limits.Turns; t != nil {
		parts = append(parts, count(*t, "turn"))
	}
	if c := a.Limits.USD; c != nil {
		parts = append(parts, fmt.Sprintf("$%g", *c))
	}
	if a.Timeout > 0 {
		parts = append(parts, shortDuration(a.Timeout.D()))
	} else {
		parts = append(parts, "the step's timeout")
	}
	if a.Effort != "" {
		parts = append(parts, "effort "+a.Effort)
	}
	return strings.Join(parts, ", ")
}

// agentChecks lists what is compared after each call.
func agentChecks(a config.Agent) []string {
	var out []string
	switch {
	case a.ReadOnly():
		out = append(out, "nothing changed in the workdir's checkout or the attached repos, except files Git ignores")
	case a.Access == harness.AccessEdit:
		out = append(out, "nothing changed in read-only repos or, from a worktree, in the project's checkout")
	}
	if len(a.Protect) > 0 {
		out = append(out, "protected files: "+strings.Join(a.Protect, ", "))
	}
	if a.Access != "" {
		out = append(out, "control files: mola.yaml, flows, prompts, hook scripts, agent CLI settings, Git hooks and config")
	}
	return out
}

func agentGaps(a config.Agent, l harness.Limiter) []string {
	var out []string
	if l != nil {
		out = l.Gaps(a.ForHarness(), a.Args)
	}
	if a.Checked() {
		out = append(out, "network use, Mola's databases, and changes in places that aren't compared")
	}
	return out
}

func quoteArgs(args []string) string {
	out := make([]string, len(args))
	for i, arg := range args {
		if out[i] = arg; arg == "" || strings.ContainsAny(arg, " \t\n*'\"$()\\;&|<>?[]{}") {
			out[i] = "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
		}
	}
	return strings.Join(out, " ")
}

// checkFlows refuses triggers and templates that can never work, and lists what
// is doubtful in flows and pools. Only mola validate does this: the project's
// other flows still work, so no other command should stop.
func checkFlows(p *config.Project) (warnings []string, err error) {
	for _, name := range slices.Sorted(maps.Keys(p.Flows)) {
		if err := trigger.Check(p.Flows[name].Trigger); err != nil {
			return nil, fmt.Errorf("flow %s: trigger: %w", name, err)
		}
	}
	templates, err := engine.CheckTemplates(p)
	if err != nil {
		return nil, err
	}
	return slices.Concat(p.TriggerWarnings(), p.StepWarnings(), templates, p.RetryWarnings(), p.FixWarnings(), p.PoolWarnings()), nil
}

// warnLimits tells mola validate's reader where a limit covers less than it
// seems to, or can be broken by something other than the agent.
func warnLimits(ctx context.Context, p *config.Project) error {
	warnings := append(p.SharedWorkdirWarnings(), p.UnpricedWarnings()...)
	for _, u := range p.Uses() {
		a := p.Agents[u.Agent]
		if !a.Checked() && !u.Review || u.Dir == "" || u.Worktree {
			continue
		}
		if _, err := os.Stat(u.Dir); err != nil {
			continue // a step may create it
		}
		found, err := workspace.InGit(ctx, u.Dir)
		if err != nil {
			return err
		}
		if found {
			continue
		}
		w := fmt.Sprintf("%s/%s (%s) works outside Git in %s, so after a call Mola can check only the control files", u.Flow, u.Step, u.Agent, u.Dir)
		if len(a.Protect) > 0 {
			w = fmt.Sprintf("%s/%s (%s) works outside Git in %s, so its calls will fail: protect needs a Git repository", u.Flow, u.Step, u.Agent, u.Dir)
		}
		if !slices.Contains(warnings, w) {
			warnings = append(warnings, w)
		}
	}
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "warning: "+displayName(w))
	}
	return nil
}

// shortDuration drops the zero parts that time.Duration prints: 45m, not 45m0s.
func shortDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}
