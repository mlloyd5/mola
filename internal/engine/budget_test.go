package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/store"
)

func TestObjectiveReservations(t *testing.T) {
	bin := t.TempDir()
	must(t, os.WriteFile(filepath.Join(bin, "claude"), []byte(`#!/bin/sh
cat >/dev/null
sleep .2
echo '{"result":"ok","total_cost_usd":0.4}'
`), 0700))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	e, fl := setupProject(t, "agents: {a: {harness: claude-code}}", `
limits: {objective_fields: [repo, number], max_objective_runs: 2, max_objective_cost_usd: 1, reserve_usd: 0.6}
steps:
 x:
  parallel: {agent: a, count: 2, prompt: hi}
`)
	ctx := t.Context()
	ev := map[string]any{"repo": "one", "number": 1}
	r, _ := runFlow(t, e, fl, ev)
	if r.Status != store.StatusLimit || r.CostUSD != .4 {
		t.Fatal(r)
	}
	b, err := e.Store.Budget(ctx, r.ID)
	must(t, err)
	if b.Runs != 1 || b.Spent != .4 || b.Reserved != 0 {
		t.Fatal(b)
	}
	fl.Step("x").Parallel.Count = 1
	r, _ = runFlow(t, e, fl, ev)
	wantSucceeded(t, r)
	r, _ = runFlow(t, e, fl, ev)
	if r.Status != store.StatusLimit || r.Steps != 0 || !strings.Contains(r.Error, "max_objective_runs") {
		t.Fatal(r)
	}
	ev["number"] = 2
	r, _ = runFlow(t, e, fl, ev)
	wantSucceeded(t, r)
	delete(ev, "repo")
	r, _ = runFlow(t, e, fl, ev)
	if r.Status != store.StatusFailed || r.Steps != 0 {
		t.Fatal(r)
	}
}

func TestUnpricedObjectiveFailsClosed(t *testing.T) {
	e, fl := setupProject(t, `
agents: {a: {harness: local}}
harnesses: {local: {command: [cat]}}
`, `
limits: {objective_fields: [issue], max_objective_cost_usd: 1, reserve_usd: 0.1}
steps:
 x: {agent: a, prompt: private}
`)
	for n := 1; n >= 0; n-- {
		r, _ := runFlow(t, e, fl, map[string]any{"issue": "a"})
		if r.Status != store.StatusLimit || r.Steps != n || !strings.Contains(r.Error, "unpriced") {
			t.Fatal(r)
		}
	}
}

func TestChangedObjectiveLimits(t *testing.T) {
	e, fl := setup(t, `
limits: {objective_fields: [issue], max_objective_runs: 2, max_objective_cost_usd: 1, reserve_usd: 0.5}
steps:
  x: {shell: 'true'}
`)
	ev := map[string]any{"issue": "a"}
	r, _ := runFlow(t, e, fl, ev)
	wantSucceeded(t, r)
	for _, c := range []struct {
		runs int
		cost float64
		want string
	}{
		{3, 1, "objective limit: max_objective_runs was 2 in the first run and is 3 now, but the first run for a piece of work fixes it; put it back, or start a new count with a new limits.objective_group"},
		{0, 2.5, "objective limit: max_objective_runs was 2 in the first run and is 0 now, and max_objective_cost_usd was 1 in the first run and is 2.5 now, but the first run for a piece of work fixes them; put them back, or start a new count with a new limits.objective_group"},
	} {
		fl.Limits.MaxObjectiveRuns, fl.Limits.MaxObjectiveCost = c.runs, c.cost
		if r, _ = runFlow(t, e, fl, ev); r.Status != store.StatusLimit || r.Error != c.want {
			t.Errorf("%s: %s", r.Status, r.Error)
		}
	}
	// The old numbers work again: a refused run doesn't count.
	fl.Limits.MaxObjectiveRuns, fl.Limits.MaxObjectiveCost = 2, 1
	r, _ = runFlow(t, e, fl, ev)
	wantSucceeded(t, r)
}
