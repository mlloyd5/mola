package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
)

// timeline lists the run's steps, with the calls and hooks of each.
func (s *snapshot) timeline(ctx context.Context, e *engine.Engine) error {
	entries, err := e.Store.Timeline(ctx, s.run)
	if err != nil {
		return err
	}
	hooks, err := e.Store.HookResults(ctx, s.run)
	if err != nil {
		return err
	}
	// take adds the hooks that belong at a place, and forgets them.
	take := func(at func(store.HookResult) bool) {
		for _, h := range hooks {
			if at(h) {
				s.hook(h)
			}
		}
		hooks = slices.DeleteFunc(hooks, at)
	}
	for i, o := range entries {
		of := func(on string) func(store.HookResult) bool {
			return func(h store.HookResult) bool { return h.Seq == o.Seq && h.Branch == o.Branch && h.On == on }
		}
		take(of(config.Before))
		s.observed(e, o)
		take(of(config.After))
		if i == len(entries)-1 || entries[i+1].Seq != o.Seq {
			take(func(h store.HookResult) bool { return h.Seq == o.Seq }) // of a call that never began
		}
	}
	return nil
}

// observed adds a step or a call.
func (s *snapshot) observed(e *engine.Engine, o store.Observation) {
	label := fmt.Sprintf("#%d %s · %s", o.Seq, o.Step, o.Kind)
	switch {
	case o.Branch >= 0:
		label = fmt.Sprintf("  └ b%d %s", o.Branch, o.Agent)
	case o.Branch == -2:
		label = "  └ judge " + o.Agent
	case o.Branch == -1:
		label = "  └ " + o.Agent
	}
	end := o.Finished
	if end.IsZero() {
		end = s.at
	}
	var more []string // what the operator acts on first, since a narrow list cuts the rest
	if o.Winner {
		more = append(more, "★ winner")
	}
	if o.Denied > 0 {
		more = append(more, plural(o.Denied, "tool call")+" refused")
	}
	if o.Score != nil {
		more = append(more, fmt.Sprintf("score %g", *o.Score))
	}
	if o.Turns > 0 {
		more = append(more, plural(o.Turns, "turn"))
	}
	detail := s.run + "  " + o.Model
	if o.Detail != "" {
		detail = e.Store.Secrets.Redact(o.Detail)
	}
	// How it went comes before its name, which can be cut.
	row := s.add(fmt.Sprintf("%d:%d", o.Seq, o.Branch), fmt.Sprintf("%s  %-12s %-24s %s", o.Started.Local().Format(time.TimeOnly), o.Status, label, strings.Join(more, "  ")),
		strings.Join(append(slices.Clone(more), detail), " · "))
	row.narrow = fmt.Sprintf("%-12s %s  %s", o.Status, strings.TrimSpace(label), strings.Join(more, "  "))
	row.word, row.tail = o.Status, spent(clock(end.Sub(o.Started)), o.Cost, o.Known)
	row.title, row.more = "step", stepEvidence(e, s.run, o.Seq)
	row.about = []string{fmt.Sprintf("#%d %s", o.Seq, o.Step)}
	if o.Branch != -3 {
		row.level, row.title = 1, "call"
		row.about = []string{fmt.Sprintf("#%d %s · %s%s", o.Seq, o.Step, branchName(o.Branch), o.Agent), "", strings.Join(append([]string{o.Status}, more...), " · ")}
		if o.Model != "" {
			row.about = append(row.about, "model "+o.Model)
		}
		if o.Detail != "" {
			row.about = append(row.about, detail)
		}
	}
	if o.Finished.IsZero() {
		row.fresh = s.at.Format(time.TimeOnly)
	}
}

// hook adds a hook under the call it ran around.
func (s *snapshot) hook(h store.HookResult) {
	started, _ := time.Parse(time.RFC3339Nano, h.Started)
	label := "    " + branchName(h.Branch) + "hook " + h.On + " " + h.Name
	why := strings.Join(strings.Fields(h.Reason), " ")
	row := s.add(fmt.Sprintf("%d:%d:%s:%s", h.Seq, h.Branch, h.On, h.Name), fmt.Sprintf("%s  %-12s %-24s %s", started.Local().Format(time.TimeOnly), h.Status, label, why), why)
	row.narrow = fmt.Sprintf("%-12s %s  %s", h.Status, strings.TrimSpace(label), why)
	row.level, row.word, row.title = 1, h.Status, "hook"
	row.tail = fmt.Sprintf("%8s", clock(h.Duration(s.at))) // hooks cost nothing
	row.about = []string{"hook " + hookLine(h), "", "step " + h.Step}
	if h.Check != "" {
		row.about = append(row.about, "check "+h.Check)
	}
	if h.Reason != "" {
		row.about = append(append(row.about, ""), strings.Split(h.Reason, "\n")...)
	}
}

// stepEvidence reads one step of a run, as mola show prints it.
func stepEvidence(e *engine.Engine, run string, seq int) func(context.Context) []string {
	return func(ctx context.Context) []string {
		_, steps, err := e.Store.GetRun(ctx, run)
		var did map[int]work
		if err == nil {
			did, err = readWork(ctx, e.Store, run)
		}
		if err != nil {
			return []string{"could not read run " + run + ": " + e.Store.Secrets.Redact(err.Error())}
		}
		var b strings.Builder
		if i := slices.IndexFunc(steps, func(r store.StepRecord) bool { return r.Seq == seq }); i >= 0 {
			showStep(e.Store, steps[i], did[seq], &b)
		} else {
			fmt.Fprintln(&b, "Not finished; what it said is saved when it ends.")
			did[seq].show("", &b)
		}
		return strings.Split(strings.Trim(b.String(), "\n"), "\n")
	}
}
