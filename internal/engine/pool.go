package engine

import (
	"context"
	"fmt"
	"math"
	mrand "math/rand"
	"sync"
	"time"

	"github.com/mlloyd5/mola/internal/bandit"
	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
)

// poolMu serializes arm selection (stats read → choose → record) and guards
// Engine.Rand, since serve runs flows concurrently.
var poolMu sync.Mutex

type armKey struct{ pool, arm string }

type pull struct {
	id       int64
	key      armKey
	branch   *BranchInfo
	won      bool
	score    *float64
	minimize bool
	cost     float64
	known    bool
	void     bool // a hook kept Mola from learning anything about the arm
}

type poolRun struct {
	mu     sync.Mutex
	sticky map[string]string
	pulls  []*pull
}

// resolveAgent maps an agent name to a concrete agent. Pools pick an arm with
// their bandit strategy (or reuse this run's arm when sticky) and record the
// pull. sticky=false forces a fresh pick even for sticky pools (parallel
// branches). Safe for concurrent use within a run.
func (e *Engine) resolveAgent(ctx context.Context, stepID, name string, rs *runState, sticky bool) (config.Agent, string, *pull, error) {
	a, ok := e.Project.Agents[name]
	if !ok {
		return config.Agent{}, "", nil, fmt.Errorf("unknown agent %q", name)
	}
	arm := name
	var selected *pull
	if a.IsPool() {
		var err error
		if arm, selected, err = e.pickArm(ctx, stepID, name, a, rs, sticky && a.IsSticky()); err != nil {
			return config.Agent{}, "", nil, fmt.Errorf("pool %s: %w", name, err)
		}
		a = e.Project.Agents[arm]
	}
	return a, arm, selected, nil
}

func (e *Engine) pickArm(ctx context.Context, stepID, name string, pool config.Agent, rs *runState, sticky bool) (string, *pull, error) {
	pr := &rs.pools
	pr.mu.Lock()
	defer pr.mu.Unlock()
	poolMu.Lock()
	defer poolMu.Unlock()

	arm, reused := "", false
	if sticky {
		arm, reused = pr.sticky[name], pr.sticky[name] != ""
	}
	if !reused {
		class := ""
		if pool.ByTask {
			class = rs.taskClass
		}
		stats, _, err := e.PoolStatsForClass(ctx, name, class)
		if err != nil {
			return "", nil, err
		}
		if e.Rand == nil {
			e.Rand = mrand.New(mrand.NewSource(time.Now().UnixNano()))
		}
		arm = bandit.Choose(pool.PoolStrategy(), stats, bandit.Options{Epsilon: pool.Epsilon, MinPulls: pool.PoolMinPulls()}, e.Rand)
	}
	id, err := e.Store.RecordPull(context.WithoutCancel(ctx), store.ArmPull{Pool: name, Arm: arm, RunID: rs.ctx.RunID, Flow: rs.ctx.Flow, Step: stepID})
	if err != nil {
		return "", nil, err
	}
	if pr.sticky == nil {
		pr.sticky = map[string]string{}
	}
	if sticky {
		pr.sticky[name] = arm
	}
	p := &pull{id: id, key: armKey{name, arm}}
	pr.pulls = append(pr.pulls, p)
	e.Log.Info("pool", "run", rs.ctx.RunID, "step", stepID, "pool", name, "arm", arm, "strategy", pool.PoolStrategy(), "reused", reused)
	return arm, p, nil
}

func normalized(a config.Agent, score float64, minimize bool) float64 {
	if bounds := a.RewardRange; len(bounds) == 2 {
		score = (score - bounds[0]) / (bounds[1] - bounds[0])
	}
	score = math.Max(0, math.Min(1, score))
	if minimize {
		return 1 - score
	}
	return score
}

// No workers are running when this is called. Run-level pulls continue to
// share a single outcome; competition modes track each actual invocation.
func (e *Engine) rewards(rs *runState, status string) map[int64]float64 {
	totals := map[armKey]float64{}
	unknown := map[armKey]bool{}
	for _, p := range rs.pools.pulls {
		totals[p.key] += p.cost
		if !p.known {
			unknown[p.key] = true
		}
	}
	out := make(map[int64]float64)
	for _, p := range rs.pools.pulls {
		if p.void {
			continue
		}
		a := e.Project.Agents[p.key.pool]
		cost, missing := totals[p.key], unknown[p.key]
		reward := 0.0
		if p.branch != nil && a.PoolReward() != config.RewardRun {
			cost, missing = p.cost, !p.known
		}
		if missing && a.CostWeight > 0 {
			continue
		}
		switch a.PoolReward() {
		case config.RewardPromoted, config.RewardImprovement, config.RewardVerified:
			// A winning pull stays unsettled until Accept commits.
			if p.won && status == store.StatusSucceeded {
				continue
			}
		case config.RewardWinner:
			if p.won && status == store.StatusSucceeded {
				reward = 1
			}
		case config.RewardScore:
			if p.branch != nil {
				if p.score != nil {
					reward = normalized(a, *p.score, p.minimize)
				}
			} else {
				objective := rs.ctx.Steps[a.RewardObjective]
				if a.RewardObjective == "" {
					for _, st := range rs.ctx.Steps {
						if st.HasBest {
							if objective != nil {
								objective = nil
								break
							}
							objective = st
						}
					}
				}
				if objective == nil || !objective.HasBest {
					continue
				}
				reward = normalized(a, objective.Best, objective.Minimize)
			}
		default:
			if status == store.StatusSucceeded {
				reward = 1
			}
		}
		out[p.id] = reward - a.CostWeight*cost
	}
	return out
}

// PoolStats returns a pool's arm statistics (for the CLI).
func (e *Engine) PoolStats(ctx context.Context, name string) ([]bandit.ArmStats, []store.ArmSummary, error) {
	return e.PoolStatsForClass(ctx, name, "")
}

func (e *Engine) PoolStatsForClass(ctx context.Context, name, class string) ([]bandit.ArmStats, []store.ArmSummary, error) {
	pool, ok := e.Project.Agents[name]
	if !ok || !pool.IsPool() {
		return nil, nil, fmt.Errorf("%q is not a pool", name)
	}
	sums, err := e.Store.ArmStatsForClass(ctx, name, pool.Pool, class)
	if err != nil {
		return nil, nil, err
	}
	stats := make([]bandit.ArmStats, len(sums))
	for i, s := range sums {
		stats[i] = bandit.NewArmStats(s.Arm, s.Pulls, s.RewardSum, s.Pending)
		stats[i].Unsettled, stats[i].Waiting = s.Unsettled, s.Waiting
	}
	return stats, sums, nil
}
