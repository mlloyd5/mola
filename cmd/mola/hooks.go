package main

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/secret"
	"github.com/mlloyd5/mola/internal/store"
)

// hookLine sums up a hook's result for mola show.
func hookLine(h store.HookResult) string {
	parts := []string{branchName(h.Branch) + h.On + " " + h.Name, h.Status}
	if h.Exit > 0 {
		parts = append(parts, fmt.Sprintf("exit %d", h.Exit))
	}
	if h.Attempt > 1 {
		parts = append(parts, fmt.Sprintf("attempt %d", h.Attempt))
	}
	return strings.Join(parts, " · ") + "  [" + h.Duration(time.Now()).Round(time.Millisecond).String() + "]"
}

// printHooks lists what runs around every agent call, in order, with commands
// as the shell gets them.
func printHooks(p *config.Project, scan *secret.Scanner, out io.Writer) {
	line := func(s string) { fmt.Fprintln(out, displayName(scan.Redact(s))) }
	for _, name := range slices.Sorted(maps.Keys(p.Flows)) {
		for _, plan := range p.HookPlans(p.Flows[name]) {
			what := fmt.Sprintf("%s/%s (%s)", name, plan.Step, plan.Agent)
			if plan.Judge {
				what = fmt.Sprintf("%s/%s (judge %s)", name, plan.Step, plan.Agent)
			}
			if len(plan.Hooks) == 0 {
				line(what + ": no hooks")
				continue
			}
			line(what)
			for _, h := range plan.Hooks {
				line("  " + describeHook(p, h))
			}
		}
	}
}

func describeHook(p *config.Project, h config.HookUse) string {
	what := fmt.Sprintf("%-6s  %s (%s", h.On, h.Name, h.Level)
	if h.Retries > 0 {
		what += fmt.Sprintf(", retries %d", h.Retries)
	}
	what += "): "
	if strings.Contains(h.Check, "{{") {
		return what + "check " + h.Check
	}
	run, timeout, err := p.HookCommand(h.Hook, h.Check)
	if err != nil {
		return what + err.Error()
	}
	if h.Check != "" {
		what += "check " + h.Check + ", "
	}
	if first, _, more := strings.Cut(strings.TrimSpace(run), "\n"); more {
		run = first + " …"
	}
	return what + run + "  [" + shortDuration(timeout) + "]"
}
