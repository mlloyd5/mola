package config

import (
	"strings"
	"testing"
)

func TestPolicyGuards(t *testing.T) {
	const experiment = "steps:\n  s:\n    parallel:\n      agent: a\n      prompt: hi\n      count: 1\n      experiment: task\n      worktree: true\n      checkpoint: tracked\n      select: best\n      score: echo 1\n      verify: 'true'\n"
	for _, tc := range []struct{ extra, why string }{
		{"auto_promote: true", "auto_promote"},
		{"measure_seed: true\n      auto_promote: true", "evaluation_version"},
		{"require_separation: true", "require_separation"},
		{"min_improvement: -1", "min_improvement"},
		{"threshold: .nan", "finite"},
		{"evaluation_files: [../secret]", "relative Git paths"},
	} {
		_, err := load(t, experiment+"      "+tc.extra+"\n")
		if err == nil || !strings.Contains(err.Error(), tc.why) {
			t.Errorf("%s: %v", tc.extra, err)
		}
	}
	if _, err := load(t, "holdout: true\n"+experiment); err == nil || !strings.Contains(err.Error(), "holdout") {
		t.Fatal(err)
	}
	if _, err := load(t, experiment+"      measure_seed: true\n      evaluation_version: v1\n      auto_promote: true\n"); err != nil {
		t.Fatal(err)
	}
	for _, limits := range []string{
		"{max_objective_runs: 3}",
		"{objective_fields: [id]}",
		"{objective_fields: [id], max_objective_cost_usd: 1}",
		"{max_cost_usd: .nan}",
		"{max_cost_usd: 1, reserve_usd: 1}",
	} {
		if _, err := load(t, "limits: "+limits+"\nsteps:\n  s: {shell: echo}\n"); err == nil {
			t.Errorf("accepted %s", limits)
		}
	}
}
