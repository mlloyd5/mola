package engine

import (
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
)

func TestMeasuredRewardPolicies(t *testing.T) {
	for _, tc := range []struct {
		mode     string
		minimize bool
		delta    int
		want     float64
	}{
		{config.RewardVerified, false, 1, .6},
		{config.RewardImprovement, true, -2, .1},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			e, fl, _ := experimentFixture(t)
			ctx := t.Context()
			e.Project.Agents["p"] = config.Agent{Pool: []string{"writer"}, Reward: tc.mode, RewardRange: []float64{0, 20}}
			pa := fl.Step("attempt").Parallel
			pa.Agent, pa.MeasureSeed, pa.Minimize, pa.RequireSeparation = "p", true, tc.minimize, true
			pa.MinImprovement = 2
			run := func(delta int) string {
				r, _ := runFlow(t, e, fl, map[string]any{"delta": delta})
				wantSucceeded(t, r)
				return r.ID
			}
			first := run(0)
			if _, err := e.Promote(ctx, first, 1); err == nil {
				t.Fatal("accepted small change")
			}
			second := run(tc.delta)
			// Settlement uses the recorded range, not today's config.
			e.Project.Agents["p"] = config.Agent{Pool: []string{"writer"}, Reward: "run"}
			_, err := e.Promote(ctx, second, 1)
			must(t, err)
			_, sums, err := e.PoolStats(ctx, "p")
			must(t, err)
			if sums[0].RewardSum != tc.want {
				t.Fatal(sums)
			}
		})
	}
}

func TestProtectedEvaluationFiles(t *testing.T) {
	e, fl, _ := experimentFixture(t)
	pa := fl.Step("attempt").Parallel
	pa.EvaluationFiles = []string{"sub/value"}
	r, _ := runFlow(t, e, fl, map[string]any{"delta": 2})
	if r.Status != store.StatusFailed || !strings.Contains(r.Error, "protected evaluation_files") {
		t.Fatal(r)
	}
	cs, err := e.Store.RunCandidates(t.Context(), r.ID)
	must(t, err)
	for _, c := range cs {
		if c.Score != nil || c.Patch == "" {
			t.Fatalf("must retain but not evaluate: %+v", c)
		}
	}
}

func TestOverlappingMeasurements(t *testing.T) {
	e, fl, _ := experimentFixture(t)
	pa := fl.Step("attempt").Parallel
	pa.MeasureSeed, pa.RequireSeparation = true, true
	r, _ := runFlow(t, e, fl, map[string]any{"delta": 1})
	wantSucceeded(t, r)
	ctx := t.Context()
	// One poor replay is enough to violate a strict separation policy,
	// even when the observed median clearly beats the seed.
	_, err := e.Store.SaveMeasurement(ctx, "throughput", r.ID+":1:1", 12, []float64{9, 12, 13})
	must(t, err)
	if _, err = e.Promote(ctx, r.ID, 1); err == nil || !strings.Contains(err.Error(), "overlap") {
		t.Fatal(err)
	}
	h, err := e.Store.History(ctx, pa.Experiment)
	must(t, err)
	if h.Experiment.Accepted != "" || len(h.Reviews) != 1 || h.Reviews[0].Stage != "separation" {
		t.Fatal(h)
	}
}

func TestSharedBudget(t *testing.T) {
	e, fl := setupPool(t, "{pool: [a]}", `
limits: {objective_group: bugs, objective_fields: [root], max_objective_runs: 1}
steps:
 x: {agent: p, prompt: ok}
`)
	r, _ := runFlow(t, e, fl, map[string]any{"root": "abc"})
	wantSucceeded(t, r)
	second := *fl
	second.Name = "follow-up"
	r, _ = runFlow(t, e, &second, map[string]any{"root": "abc"})
	if r.Status != store.StatusLimit || r.Steps != 0 {
		t.Fatal(r)
	}
}
