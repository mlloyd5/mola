package engine

import (
	"context"
	"fmt"
	"log/slog"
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

// poolRun tracks the pool choices made in one run. Its zero value is ready.
type poolRun struct {
	mu     sync.Mutex
	sticky map[string]string  // pool → arm, for sticky pools
	pull   map[armKey]int64   // latest pull id, to attribute cost
	cost   map[armKey]float64 // cost attributed to the arm in this run
	order  []armKey           // first-use order
}

// resolveAgent maps an agent name to a concrete agent. Pools pick an arm with
// their bandit strategy (or reuse this run's arm when sticky) and record the
// pull. sticky=false forces a fresh pick even for sticky pools (parallel
// branches). Safe for concurrent use within a run.
func (e *Engine) resolveAgent(ctx context.Context, stepID, name string, rs *runState, sticky bool) (config.Agent, string, error) {
	a, ok := e.Project.Agents[name]
	if !ok {
		return config.Agent{}, "", fmt.Errorf("unknown agent %q", name)
	}
	arm := name
	if a.IsPool() {
		var err error
		if arm, err = e.pickArm(ctx, stepID, name, a, rs, sticky && a.IsSticky()); err != nil {
			return config.Agent{}, "", fmt.Errorf("pool %s: %w", name, err)
		}
		a = e.Project.Agents[arm]
	}
	return a, arm, nil
}

func (e *Engine) pickArm(ctx context.Context, stepID, name string, pool config.Agent, rs *runState, sticky bool) (string, error) {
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
		stats, _, err := e.PoolStats(ctx, name)
		if err != nil {
			return "", err
		}
		if e.Rand == nil {
			e.Rand = mrand.New(mrand.NewSource(time.Now().UnixNano()))
		}
		arm = bandit.Choose(pool.PoolStrategy(), stats, bandit.Options{Epsilon: pool.Epsilon, MinPulls: pool.PoolMinPulls()}, e.Rand)
	}
	id, err := e.Store.RecordPull(context.WithoutCancel(ctx), store.ArmPull{Pool: name, Arm: arm, RunID: rs.ctx.RunID, Flow: rs.ctx.Flow, Step: stepID})
	if err != nil {
		return "", err
	}
	if pr.pull == nil {
		pr.sticky, pr.pull, pr.cost = map[string]string{}, map[armKey]int64{}, map[armKey]float64{}
	}
	if sticky {
		pr.sticky[name] = arm
	}
	k := armKey{name, arm}
	if _, seen := pr.pull[k]; !seen {
		pr.order = append(pr.order, k)
	}
	pr.pull[k] = id
	e.Log.Info("pool", "run", rs.ctx.RunID, "step", stepID, "pool", name, "arm", arm, "strategy", pool.PoolStrategy(), "reused", reused)
	return arm, nil
}

// addPoolCost attributes a prompt's cost to the arm a pool resolved to. It is
// a no-op for concrete agents.
func (e *Engine) addPoolCost(ctx context.Context, rs *runState, name, arm string, cost float64) {
	if cost == 0 {
		return
	}
	pr := &rs.pools
	pr.mu.Lock()
	defer pr.mu.Unlock()
	k := armKey{name, arm}
	id, ok := pr.pull[k]
	if !ok {
		return
	}
	pr.cost[k] += cost
	if err := e.Store.AddPullCost(context.WithoutCancel(ctx), id, cost); err != nil {
		e.Log.Warn("pool cost", "pool", name, "arm", arm, "err", err)
	}
}

// settlePools writes the reward of every arm used in the run. Runs whose
// parent context was cancelled are left unsettled so they never count.
func (e *Engine) settlePools(ctx context.Context, rs *runState, status string, log *slog.Logger) {
	pr := &rs.pools
	pr.mu.Lock()
	defer pr.mu.Unlock()
	if len(pr.order) == 0 {
		return
	}
	if ctx.Err() != nil && status != store.StatusSucceeded {
		log.Info("pool rewards not settled: run was cancelled")
		return
	}
	for _, k := range pr.order {
		pool := e.Project.Agents[k.pool]
		reward := 0.0
		switch pool.PoolReward() {
		case config.RewardScore:
			if rs.ctx.HasBest {
				reward = math.Max(0, math.Min(1, rs.ctx.Best))
			}
		default:
			if status == store.StatusSucceeded {
				reward = 1
			}
		}
		reward -= pool.CostWeight * pr.cost[k]
		if err := e.Store.SetRunReward(context.WithoutCancel(ctx), rs.ctx.RunID, k.pool, k.arm, reward); err != nil {
			log.Warn("pool reward", "pool", k.pool, "arm", k.arm, "err", err)
			continue
		}
		log.Info("pool reward", "pool", k.pool, "arm", k.arm, "reward", reward)
	}
}

// PoolStats returns a pool's arm statistics (for the CLI).
func (e *Engine) PoolStats(ctx context.Context, name string) ([]bandit.ArmStats, []store.ArmSummary, error) {
	pool, ok := e.Project.Agents[name]
	if !ok || !pool.IsPool() {
		return nil, nil, fmt.Errorf("%q is not a pool", name)
	}
	sums, err := e.Store.ArmStats(ctx, name, pool.Pool)
	if err != nil {
		return nil, nil, err
	}
	stats := make([]bandit.ArmStats, len(sums))
	for i, s := range sums {
		stats[i] = bandit.NewArmStats(s.Arm, s.Pulls, s.RewardSum, s.Pending)
	}
	return stats, sums, nil
}
