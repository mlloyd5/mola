package config

import (
	"fmt"
	"slices"

	"github.com/mlloyd5/mola/internal/bandit"
)

// Pool reward modes.
const (
	RewardRun   = "run"   // 1 if the run succeeded, else 0
	RewardScore = "score" // the run's best score, clamped to [0,1]
)

// IsPool reports whether the agent is a pool of other agents.
func (a Agent) IsPool() bool { return len(a.Pool) > 0 }

// IsSticky reports whether a pool keeps one arm for the whole run (default true).
func (a Agent) IsSticky() bool { return a.Sticky == nil || *a.Sticky }

// PoolStrategy returns the strategy, defaulting to thompson.
func (a Agent) PoolStrategy() string {
	if a.Strategy == "" {
		return bandit.Thompson
	}
	return a.Strategy
}

// PoolReward returns the reward mode, defaulting to run.
func (a Agent) PoolReward() string {
	if a.Reward == "" {
		return RewardRun
	}
	return a.Reward
}

// PoolMinPulls returns min_pulls, defaulting to 1.
func (a Agent) PoolMinPulls() int {
	if a.MinPulls <= 0 {
		return 1
	}
	return a.MinPulls
}

func (p *Project) validatePool(name string, a Agent) error {
	if a.Harness != "" || a.Model != "" || len(a.Args) > 0 || a.Workdir != "" || len(a.Env) > 0 || a.Timeout != 0 {
		return fmt.Errorf("agent %s: a pool cannot set harness, model, args, workdir, env or timeout (set them on its members)", name)
	}
	seen := map[string]bool{}
	for _, m := range a.Pool {
		member, ok := p.Agents[m]
		if !ok {
			return fmt.Errorf("agent %s: pool member %q is not an agent", name, m)
		}
		if member.IsPool() {
			return fmt.Errorf("agent %s: pool member %q is itself a pool (nested pools are not supported)", name, m)
		}
		if seen[m] {
			return fmt.Errorf("agent %s: pool member %q listed twice", name, m)
		}
		seen[m] = true
	}
	if !slices.Contains(bandit.Strategies, a.PoolStrategy()) {
		return fmt.Errorf("agent %s: unknown strategy %q (want one of %v)", name, a.Strategy, bandit.Strategies)
	}
	if r := a.PoolReward(); r != RewardRun && r != RewardScore {
		return fmt.Errorf("agent %s: unknown reward %q (want run or score)", name, a.Reward)
	}
	if a.Epsilon < 0 || a.Epsilon > 1 {
		return fmt.Errorf("agent %s: epsilon must be in [0,1]", name)
	}
	if a.CostWeight < 0 || a.MinPulls < 0 {
		return fmt.Errorf("agent %s: cost_weight and min_pulls must not be negative", name)
	}
	return nil
}

// checkNotPool rejects pool-only keys on a concrete agent.
func (a Agent) checkNotPool(name string) error {
	if a.Strategy != "" || a.Epsilon != 0 || a.Sticky != nil || a.Reward != "" || a.CostWeight != 0 || a.MinPulls != 0 {
		return fmt.Errorf("agent %s: strategy, epsilon, sticky, reward, cost_weight and min_pulls only apply to pools", name)
	}
	return nil
}
