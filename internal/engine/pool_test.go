package engine

import (
	"context"
	"io"
	"log/slog"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/bandit"
	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/store"
)

// setupPool writes a project with echo agents a and b, pool p over them and
// one flow, and returns an engine for it.
func setupPool(t *testing.T, pool, flowYAML string) (*Engine, *config.Flow) {
	t.Helper()
	dir := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(dir, "flows"), 0o755))
	agents := "agents:\n  a: {harness: echo}\n  b: {harness: echo}\n  p: " + pool + "\n" +
		"  env-agent: {harness: show-env}\n  q: {pool: [env-agent]}\n" +
		"harnesses:\n  show-env: {command: [sh, -c, 'echo $MOLA_AGENT']}\n"
	must(t, os.WriteFile(filepath.Join(dir, "mola.yaml"), []byte(agents), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "flows", "f.yaml"), []byte(flowYAML), 0o644))
	p, err := config.Load(dir)
	must(t, err)
	st, err := store.Open(filepath.Join(p.Settings.StateDir, "mola.db"))
	must(t, err)
	t.Cleanup(func() { st.Close() })
	return &Engine{Project: p, Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Rand: rand.New(rand.NewSource(1))}, p.Flows["f"]
}

const rewardBFlow = `
steps:
  x:
    agent: p
    prompt: hi
    next: check
  check:
    gate: test "{{ .Steps.x.Agent }}" = b
    then: done
    else: fail
`

func pulls(t *testing.T, e *Engine, runID string) []store.ArmPull {
	t.Helper()
	ps, err := e.Store.RunPulls(context.Background(), runID)
	must(t, err)
	return ps
}

func TestPoolLearnsBestArm(t *testing.T) {
	e, fl := setupPool(t, "{pool: [a, b], strategy: round_robin}", rewardBFlow)
	for i := 0; i < 6; i++ {
		r, _ := runFlow(t, e, fl, nil)
		ps := pulls(t, e, r.ID)
		if len(ps) != 1 || ps[0].Reward == nil {
			t.Fatalf("run %d: pulls %+v", i, ps)
		}
		want := map[string]float64{"a": 0, "b": 1}[ps[0].Arm]
		if *ps[0].Reward != want {
			t.Fatalf("run %d: arm %s reward %v, want %v (status %s)", i, ps[0].Arm, *ps[0].Reward, want, r.Status)
		}
		wantArm := []string{"a", "b"}[i%2] // round robin alternates
		if ps[0].Arm != wantArm {
			t.Fatalf("run %d: arm %s, want %s", i, ps[0].Arm, wantArm)
		}
	}
	stats, _, err := e.PoolStats(context.Background(), "p")
	must(t, err)
	if stats[0].Pulls != 3 || stats[0].RewardSum != 0 || stats[1].Pulls != 3 || stats[1].RewardSum != 3 {
		t.Fatalf("stats %+v", stats)
	}

	// Switch to Thompson: b should dominate.
	pool := e.Project.Agents["p"]
	pool.Strategy = "thompson"
	e.Project.Agents["p"] = pool
	e.Rand = rand.New(rand.NewSource(7))
	nb := 0
	for i := 0; i < 20; i++ {
		r, _ := runFlow(t, e, fl, nil)
		if r.Status == store.StatusSucceeded {
			nb++
		}
	}
	if nb <= 10 {
		t.Fatalf("thompson chose b in %d/20 runs", nb)
	}
}

const twoVisitFlow = `
steps:
  x: {agent: p, prompt: one, next: y}
  y: {agent: p, prompt: two, next: check}
  check:
    gate: echo "{{ .Steps.x.Agent }} {{ .Steps.y.Agent }}"
    then: done
    else: done
`

func TestPoolSticky(t *testing.T) {
	e, fl := setupPool(t, "{pool: [a, b], strategy: round_robin}", twoVisitFlow)
	r, steps := runFlow(t, e, fl, nil)
	if got := steps[2].Output; got != "a a\n" {
		t.Fatalf("sticky arms: %q", got)
	}
	ps := pulls(t, e, r.ID)
	if len(ps) != 2 || ps[0].Arm != "a" || ps[1].Arm != "a" || ps[0].Step != "x" || ps[1].Step != "y" {
		t.Fatalf("pulls %+v", ps)
	}
	stats, _, _ := e.PoolStats(context.Background(), "p")
	if stats[0].Pulls != 1 || stats[0].RewardSum != 1 {
		t.Fatalf("sticky run should count once: %+v", stats)
	}
}

func TestPoolNonSticky(t *testing.T) {
	e, fl := setupPool(t, "{pool: [a, b], strategy: round_robin, sticky: false}", twoVisitFlow)
	r, steps := runFlow(t, e, fl, nil)
	if got := steps[2].Output; got != "a b\n" {
		t.Fatalf("non-sticky arms: %q", got)
	}
	stats, _, _ := e.PoolStats(context.Background(), "p")
	if stats[0].Pulls != 1 || stats[1].Pulls != 1 || stats[0].RewardSum != 1 || stats[1].RewardSum != 1 {
		t.Fatalf("stats %+v", stats)
	}
	if ps := pulls(t, e, r.ID); len(ps) != 2 {
		t.Fatalf("pulls %+v", ps)
	}
}

func TestPoolScoreRewardAndCostWeight(t *testing.T) {
	e, fl := setupPool(t, "{pool: [a, b], reward: score, cost_weight: 2}", `
steps:
  x: {agent: p, prompt: hi, next: s}
  s: {score: echo 0.7, then: done, else: done}
`)
	r, _ := runFlow(t, e, fl, nil)
	ps := pulls(t, e, r.ID)
	if len(ps) != 1 || ps[0].Reward == nil || *ps[0].Reward != 0.7 {
		t.Fatalf("pulls %+v", ps)
	}
	// Exercise a real prompt through a stub that reports a non-zero cost.
	bin := t.TempDir()
	must(t, os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\ncat >/dev/null\necho '{\"result\":\"ok\",\"total_cost_usd\":0.1}'\n"), 0700))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	for _, arm := range []string{"a", "b"} {
		e.Project.Agents[arm] = config.Agent{Harness: "claude-code"}
	}
	fl.Step("s").Score = "echo 1.5"
	r, _ = runFlow(t, e, fl, nil)
	ps = pulls(t, e, r.ID)
	if len(ps) != 1 || ps[0].CostUSD != .1 || ps[0].Reward == nil || *ps[0].Reward != .8 {
		t.Fatalf("pulls %+v", ps)
	}
}

func TestPoolCancelledRunUnsettled(t *testing.T) {
	e, fl := setupPool(t, "{pool: [a, b]}", `
steps:
  x: {agent: p, prompt: hi, next: wait}
  wait: {shell: sleep 10}
`)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	r, err := e.Run(ctx, fl, event.Event{ID: "e1"})
	must(t, err)
	if r.Status != store.StatusFailed {
		t.Fatalf("status %s", r.Status)
	}
	ps := pulls(t, e, r.ID)
	if len(ps) != 1 || ps[0].Reward != nil {
		t.Fatalf("cancelled run should stay unsettled: %+v", ps)
	}
	stats, sums, _ := e.PoolStats(context.Background(), "p")
	if stats[0].Pulls+stats[1].Pulls != 0 || sums[0].Pending+sums[1].Pending != 0 {
		t.Fatalf("stats %+v sums %+v", stats, sums)
	}
}

func TestConcreteAgentName(t *testing.T) {
	e, fl := setupPool(t, "{pool: [a]}", `
steps:
  x: {agent: b, prompt: hi, next: check}
  check: {gate: 'test "{{ .Steps.x.Agent }}" = b', then: done, else: fail}
`)
	r, _ := runFlow(t, e, fl, nil)
	if r.Status != store.StatusSucceeded {
		t.Fatalf("status %s %s", r.Status, r.Error)
	}
}

func TestPoolAgentEnv(t *testing.T) {
	e, fl := setupPool(t, "{pool: [a]}", "steps:\n  x: {agent: q, prompt: hi}\n")
	_, steps := runFlow(t, e, fl, nil)
	if steps[0].Output != "env-agent\n" {
		t.Fatalf("MOLA_AGENT: %q", steps[0].Output)
	}
}

// Parallel branches resolve a (sticky) pool independently and concurrently;
// round robin spreads them across arms and every arm used is settled.
func TestParallelBranchesUsePool(t *testing.T) {
	e, fl := setupPool(t, "{pool: [a, b], strategy: round_robin}", `
steps:
  fan:
    parallel:
      count: 4
      agent: p
      prompt: "branch {{ .Branch.Index }}"
      select: all
`)
	r, _ := runFlow(t, e, fl, nil)
	if r.Status != store.StatusSucceeded {
		t.Fatalf("status=%s err=%s", r.Status, r.Error)
	}
	used := map[string]int{}
	for _, p := range pulls(t, e, r.ID) {
		used[p.Arm]++
		if p.Reward == nil || *p.Reward != 1 {
			t.Fatalf("pull not settled: %+v", p)
		}
	}
	if used["a"] == 0 || used["b"] == 0 {
		t.Fatalf("want both arms used across branches, got %v", used)
	}
}

// A member whose runs never give a result must not keep the pool from trying
// the others.
func TestPoolMovesOnWithoutResults(t *testing.T) {
	for name, c := range map[string]struct{ agents, pool, step string }{
		"timeout":      {"  bad: {harness: hang, timeout: 50ms}\n  good: {harness: echo}\n", "", ""},
		"before hook":  {"  bad: {harness: echo}\n  good: {harness: echo}\n", "", `, before: [{name: h, run: 'test "$MOLA_AGENT" != bad'}]`},
		"after hook":   {"  bad: {harness: echo}\n  good: {harness: echo}\n", "", `, after: [{name: h, run: 'test "$MOLA_AGENT" != bad || exit 2'}]`},
		"unknown cost": {"  bad: {harness: free}\n  good: {harness: free}\n", ", cost_weight: 1", ""},
	} {
		for _, strategy := range bandit.Strategies {
			e, fl := setupProject(t, "harnesses:\n  hang: {command: [sleep, \"5\"]}\n  free: {command: [cat]}\nagents:\n"+c.agents+
				"  p: {pool: [bad, good], strategy: "+strategy+c.pool+"}\n", "steps:\n  x: {agent: p, prompt: hi"+c.step+"}\n")
			e.Rand = rand.New(rand.NewSource(1)) // thompson could pick bad every time
			var arms []string
			for range 6 {
				r, _ := runFlow(t, e, fl, nil)
				arms = append(arms, pulls(t, e, r.ID)[0].Arm)
			}
			if arms[0] != "bad" || arms[1] != "good" || !slices.Contains(arms[2:], "good") {
				t.Errorf("%s, %s: picked %v", name, strategy, arms)
			}
			// Only which member is next changed, not what counts.
			stats, sums, err := e.PoolStats(context.Background(), "p")
			must(t, err)
			if stats[0].Pulls != 0 || sums[0].Pending != 0 || sums[0].Unsettled != count(arms, "bad") {
				t.Errorf("%s, %s: %+v after %v", name, strategy, sums[0], arms)
			}
		}
	}
}

func count(arms []string, arm string) (n int) {
	for _, a := range arms {
		if a == arm {
			n++
		}
	}
	return n
}

// A winner has no result before its promotion. It must stay in the choice,
// whatever the order and number of the others.
func TestEpsilonKeepsAWinnerThatWaits(t *testing.T) {
	for _, c := range []struct {
		pool     []string
		minPulls int
	}{
		{[]string{"bad", "good"}, 1}, {[]string{"bad", "good"}, 2}, {[]string{"worst", "bad", "good"}, 1},
	} {
		e, fl, _ := experimentFixture(t)
		for name, n := range map[string]string{"good": "5", "bad": "1", "worst": "0"} {
			e.Project.Harnesses[name] = config.HarnessDef{Command: []string{"sh", "-c", "cat >/dev/null; echo " + n + " | tee value"}}
			e.Project.Agents[name] = config.Agent{Harness: name}
		}
		e.Project.Agents["p"] = config.Agent{Pool: c.pool, Strategy: bandit.Epsilon, Reward: config.RewardPromoted, MinPulls: c.minPulls}
		fl.Step("attempt").Parallel.Agent = "p"
		for i := range 3 {
			r, _ := runFlow(t, e, fl, map[string]any{"delta": 1})
			wantSucceeded(t, r)
			var arms []string
			for _, p := range pulls(t, e, r.ID) {
				arms = append(arms, p.Arm)
			}
			if i > 0 && !slices.Contains(arms, "good") {
				t.Errorf("%v, min_pulls %d: run %d picked %v", c.pool, c.minPulls, i, arms)
			}
		}
	}
}

// One run without a result, here a timeout, must not shut a good member out,
// also if another one works at times.
func TestEpsilonGivesAnotherChanceAfterATimeout(t *testing.T) {
	for _, c := range []struct{ order, bad string }{
		{"bad, good", "false"}, {"good, bad", "false"}, {"good, bad", "test -e once && exit 1; touch once"},
	} {
		e, fl := setupProject(t, "harnesses:\n  bad: {command: [sh, -c, '"+c.bad+"']}\n  good: {command: [sh, -c, 'test -e tried || { touch tried; exec sleep 5; }']}\n"+
			"agents:\n  bad: {harness: bad}\n  good: {harness: good, timeout: 300ms}\n  p: {pool: ["+c.order+"], strategy: epsilon}\n",
			"steps:\n  x: {agent: p, prompt: hi}\n")
		var arms []string
		for range 7 {
			r, _ := runFlow(t, e, fl, nil)
			arms = append(arms, pulls(t, e, r.ID)[0].Arm)
		}
		if count(arms[4:], "good") != 3 {
			t.Errorf("[%s], bad runs %q: picked %v", c.order, c.bad, arms)
		}
	}
}
