package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadAgents(t *testing.T, agents string) (*Project, error) {
	t.Helper()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "flows"), 0o755)
	os.WriteFile(filepath.Join(dir, "mola.yaml"), []byte("agents:\n  a: {harness: echo}\n  b: {harness: echo}\n"+agents), 0o644)
	os.WriteFile(filepath.Join(dir, "flows", "f.yaml"), []byte("steps:\n  s: {agent: p, prompt: hi}\n"), 0o644)
	return Load(dir)
}

func TestPoolValid(t *testing.T) {
	p, err := loadAgents(t, "  p: {pool: [a, b], strategy: ucb, sticky: false, reward: score, cost_weight: 0.5, min_pulls: 2}\n")
	if err != nil {
		t.Fatal(err)
	}
	a := p.Agents["p"]
	if !a.IsPool() || a.IsSticky() || a.PoolStrategy() != "ucb" || a.PoolReward() != "score" || a.PoolMinPulls() != 2 {
		t.Fatalf("%+v", a)
	}
	p, err = loadAgents(t, "  p: {pool: [a]}\n")
	if err != nil {
		t.Fatal(err)
	}
	if a := p.Agents["p"]; !a.IsSticky() || a.PoolStrategy() != "thompson" || a.PoolReward() != "run" || a.PoolMinPulls() != 1 {
		t.Fatalf("defaults: %+v", a)
	}
}

func TestPoolValidationErrors(t *testing.T) {
	cases := map[string]string{
		"  p: {pool: [a, nope]}\n":                "not an agent",
		"  p: {pool: [a, q]}\n  q: {pool: [b]}\n": "itself a pool",
		"  p: {pool: [a], harness: echo}\n":       "cannot set harness",
		"  p: {pool: [a], strategy: greedy}\n":    "unknown strategy",
		"  p: {pool: [a], reward: vibes}\n":       "unknown reward",
		"  p: {pool: [a], epsilon: 2}\n":          "epsilon",
		"  p: {pool: [a, a]}\n":                   "twice",
		"  p: {harness: echo, strategy: ucb}\n":   "only apply to pools",
		"  p: {model: x}\n":                       "harness is required",
		"  p: {pool: [a], cost_weight: -1}\n":     "negative",
	}
	for agents, want := range cases {
		_, err := loadAgents(t, agents)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("agents %q: want error containing %q, got %v", agents, want, err)
		}
	}
}
