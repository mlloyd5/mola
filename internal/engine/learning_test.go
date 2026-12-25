package engine

import (
	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
	"os"
	"path/filepath"
	"testing"
)

func TestIndependentScoresAndMinimizedReward(t *testing.T) {
	e, fl := setupPool(t, "{pool: [a], reward: score, reward_objective: latency, reward_range: [0, 100]}", `
steps:
 x: {agent: p, prompt: hi, next: quality}
 quality: {score: echo 0.8, then: latency, else: latency}
 latency: {score: echo 25, minimize: true, then: check, else: check, regress: fail}
 check: {gate: 'test "{{.Steps.quality.Best}} {{.Steps.latency.Best}} {{len .Scores}} {{.Best}}" = "0.8 25 1 25"', then: done, else: fail}
`)
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	p := pulls(t, e, r.ID)[0]
	if p.Reward == nil || *p.Reward != .75 {
		t.Fatal(p)
	}
}
func TestPerBranchRewardsAndCosts(t *testing.T) {
	bin := t.TempDir()
	must(t, os.WriteFile(filepath.Join(bin, "claude"), []byte(`#!/bin/sh
cat >/dev/null
case $MOLA_BRANCH_INDEX in
0) sleep .1; cost=0.1;;
1) cost=0.2;;
esac
echo '{"result":"ok","total_cost_usd":'$cost'}'
`), 0700))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	e, fl := setupProject(t, `agents:
 a: {harness: claude-code}
 p: {pool: [a], reward: winner, cost_weight: 1}
`, `steps:
 x:
  parallel: {agent: p, count: 2, concurrency: 2, prompt: test, select: best, score: 'echo "$MOLA_BRANCH_INDEX"'}
`)
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	calls, err := e.Store.Invocations(t.Context(), r.ID)
	must(t, err)
	ps := pulls(t, e, r.ID)
	if len(calls) != 2 || len(ps) != 2 {
		t.Fatal(calls, ps)
	}
	for _, c := range calls {
		p := ps[0]
		if p.ID != c.PullID { // the branches start in any order
			p = ps[1]
		}
		if c.PullID != p.ID || !c.Known || p.CostUSD != []float64{.1, .2}[c.Branch] || p.Reward == nil || *p.Reward != []float64{-.1, .8}[c.Branch] {
			t.Fatalf("%+v %+v", c, p)
		}
	}
	_, sums, err := e.PoolStats(t.Context(), "p")
	must(t, err)
	if sums[0].Pulls != 2 {
		t.Fatal(sums)
	}
}
func TestPromotedOnlyAfterDecision(t *testing.T) {
	e, fl, _ := experimentFixture(t)
	e.Project.Agents["p"] = config.Agent{Pool: []string{"writer"}, Reward: config.RewardPromoted}
	fl.Step("attempt").Parallel.Agent = "p"
	r, _ := runFlow(t, e, fl, map[string]any{"delta": 1})
	wantSucceeded(t, r)
	for _, p := range pulls(t, e, r.ID) {
		if p.Reward != nil && *p.Reward != 0 {
			t.Fatal(p)
		}
	}
	_, err := e.Promote(t.Context(), r.ID, 1)
	must(t, err)
	_, sums, err := e.PoolStats(t.Context(), "p")
	must(t, err)
	if sums[0].Pulls != 2 || sums[0].RewardSum != 1 {
		t.Fatal(sums)
	}
}
func TestBlindJudgmentAndThreshold(t *testing.T) {
	e, fl := setupProject(t, twoAgents, `steps:
 x:
  parallel:
   branches: [{agent: dry}, {agent: dry2}]
   prompt: hi
   select: judge
   blind: true
   judge: dry
   judge_prompt: '{"winner":0,"agent":"{{ (index .Candidates 1).Agent }}","out":"{{ (index .Candidates 0).Output }}"}'
`)
	r, steps := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	if steps[0].Judgment != `{"winner":0,"agent":"","out":"hi"}` {
		t.Fatal(steps)
	}
	pa := fl.Step("x").Parallel
	minScore := .8
	pa.Select, pa.Score, pa.Threshold = "best", "echo .7", &minScore
	r, _ = runFlow(t, e, fl, nil)
	if r.Status != store.StatusFailed {
		t.Fatal(r)
	}
	cs, err := e.Store.RunCandidates(t.Context(), r.ID)
	must(t, err)
	if cs[0].Winner || cs[1].Winner {
		t.Fatal(cs)
	}
}
