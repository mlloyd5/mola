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
