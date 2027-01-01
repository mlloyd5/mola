package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/harness"
	"github.com/mlloyd5/mola/internal/store"
)

// signs are what an operator should know about a run before trusting its
// result: a word or two each for a list, and a line each for its text.
type signs struct {
	words, lines []string
	accept       string // what its accept step decided, "" without one
}

// readSigns sums up what went wrong in a run's calls and hooks. A hook that
// refused a step counts only if it was not satisfied later.
func readSigns(did map[int]work) signs {
	var s signs
	said := map[string]bool{}
	say := func(word string) {
		if !said[word] {
			said[word] = true
			s.words = append(s.words, word)
		}
	}
	last := map[string]store.HookResult{} // by place
	var places []string
	denied := 0
	for _, seq := range slices.Sorted(maps.Keys(did)) {
		w := did[seq]
		for _, c := range w.calls {
			if word := outcomeWord(c.Outcome); word != "" {
				say(word)
			}
			denied += len(c.Denials)
			if bad := c.Outcome != string(harness.OK) && c.Outcome != "running"; bad || len(c.Denials) > 0 {
				line := c.Step + ": " + callName(c) + " " + c.Outcome
				if bad && c.Detail != "" {
					line += ": " + strings.Join(strings.Fields(c.Detail), " ")
				}
				s.lines = append(s.lines, line)
				for _, d := range c.Denials {
					s.lines = append(s.lines, "  refused tool call: "+d)
				}
			}
		}
		for _, h := range w.hooks {
			at := fmt.Sprint(h.Step, "\x00", h.Branch, "\x00", h.On, "\x00", h.Name)
			if _, seen := last[at]; !seen {
				places = append(places, at)
			}
			last[at] = h
		}
	}
	for _, at := range places {
		h := last[at]
		if h.Status != store.HookRefused && h.Status != store.HookBroken {
			continue
		}
		say("hook " + h.Status)
		line := fmt.Sprintf("%s: hook %s %s %s", h.Step, h.On, h.Name, h.Status)
		if h.Reason != "" {
			line += ": " + strings.Join(strings.Fields(h.Reason), " ")
		}
		s.lines = append(s.lines, line)
	}
	if denied > 0 {
		s.words = append(s.words, count(denied, "tool call")+" refused")
	}
	// How many there are doesn't change later, unlike what became of them.
	found := 0
	for _, w := range did {
		for _, f := range w.findings {
			if f.Status != store.FindingInvalid {
				found++
			}
		}
	}
	if found > 0 {
		s.words = append(s.words, count(found, "finding"))
	}
	for _, w := range did {
		if w.accepted != nil { // a run has only one
			say(w.accepted.word())
			s.accept = w.accepted.why()
			s.lines = append(s.lines, s.accept)
		}
	}
	return s
}

// outcomeWord is what a call's outcome adds to "failed", or "".
func outcomeWord(outcome string) string {
	switch harness.Outcome(outcome) {
	case harness.LimitTurns, harness.LimitCost:
		return "hit a limit"
	case harness.RateLimited:
		return "rate limited"
	case harness.Auth:
		return "not signed in"
	case harness.Denied:
		return "denied"
	case harness.Violation:
		return "violation"
	case harness.Timeout:
		return "timed out"
	case harness.Incomplete:
		return "incomplete"
	}
	return ""
}

// signsOf reads the signs of a finished run once, since they no longer change.
func (s *site) signsOf(ctx context.Context, st *store.Store, run *store.Run) (signs, error) {
	s.mu.Lock()
	got, ok := s.signs[run.ID]
	s.mu.Unlock()
	if ok {
		return got, nil
	}
	did, err := readWork(ctx, st, run.ID)
	if err != nil {
		return signs{}, err
	}
	got = readSigns(did)
	pending := slices.ContainsFunc(slices.Collect(maps.Values(did)), func(w work) bool {
		return w.accepted != nil && w.accepted.after != nil && w.accepted.after.State == store.AcceptancePending
	})
	if run.FinishedAt != nil && !pending {
		s.mu.Lock()
		if s.signs == nil {
			s.signs = map[string]signs{}
		}
		s.signs[run.ID] = got
		s.mu.Unlock()
	}
	return got, nil
}

// runEvidence reads a run for a row about it.
func runEvidence(eng *engine.Engine, id string) func(context.Context) []string {
	return func(ctx context.Context) []string {
		lines, err := evidence(ctx, eng.Store, id)
		if err != nil {
			return []string{"could not read run " + id + ": " + eng.Store.Secrets.Redact(err.Error())}
		}
		return lines
	}
}

// evidence sums up run id: how it ended, what went wrong on the way and what
// it said last, then all of its steps as mola show prints them.
func evidence(ctx context.Context, st *store.Store, id string) ([]string, error) {
	r, steps, err := st.GetRun(ctx, id)
	if err != nil {
		return nil, err
	}
	bySeq, err := readWork(ctx, st, id)
	if err != nil {
		return nil, err
	}
	out := []string{"Run " + r.ID, fmt.Sprintf("%s · %s · %s · %s · %s", r.Flow, r.Status, plural(r.Steps, "step"), dollars(r.CostUSD, r.CostKnown), clock(took(r, time.Now())))}
	if r.Error != "" {
		out = append(out, "error: "+st.Secrets.Redact(strings.Join(strings.Fields(r.Error), " ")))
	}
	for _, l := range readSigns(bySeq).lines {
		out = append(out, "! "+st.Secrets.Redact(l))
	}
	out = append(out, reviewLines(bySeq)...)
	const most = 12
	if said, text := lastSaid(steps, bySeq); text != "" {
		lines := strings.Split(displayText(text), "\n")
		out = append(out, "", "Last output, of "+said)
		out = append(out, lines[:min(most, len(lines))]...)
		if len(lines) > most {
			out = append(out, fmt.Sprintf("… %d more lines below", len(lines)-most))
		}
	}
	var b strings.Builder
	showSteps(st, steps, bySeq, &b)
	return append(append(out, "", "Steps"), strings.Split(strings.Trim(b.String(), "\n"), "\n")...), nil
}

// reviewLines lists what a run's reviewers reported, and how to settle it.
func reviewLines(did map[int]work) []string {
	var out []string
	for _, seq := range slices.Sorted(maps.Keys(did)) {
		did[seq].showReviews(func(what, _ string) { out = append(out, what) })
	}
	if len(out) == 0 {
		return nil
	}
	out = append([]string{"", "Reviews"}, out...)
	if slices.ContainsFunc(out, func(l string) bool { return strings.HasPrefix(l, "finding ") }) {
		out = append(out, "mola finding show, confirm or dismiss, with a number, settles one")
	}
	return out
}

// lastSaid is the last output of an agent, or of any step if none ran. A
// review's is JSON with what reviewLines lists, and so is an accept step's.
func lastSaid(steps []store.StepRecord, did map[int]work) (step, text string) {
	for i := len(steps) - 1; i >= 0; i-- {
		out := strings.TrimSpace(steps[i].Output)
		if w := did[steps[i].Seq]; out == "" || len(w.reports) > 0 || w.accepted != nil {
			continue
		}
		if k := steps[i].Kind; k == config.KindPrompt || k == config.KindParallel {
			return steps[i].Step, out
		}
		if text == "" {
			step, text = steps[i].Step, out
		}
	}
	return step, text
}

// clock rounds how long something took to what is worth reading.
func clock(d time.Duration) time.Duration {
	if d < 10*time.Second {
		return d.Round(10 * time.Millisecond)
	}
	return d.Round(time.Second)
}
