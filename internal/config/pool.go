package config

import (
	"fmt"
	"math"
	"reflect"
	"slices"

	"github.com/mlloyd5/mola/internal/bandit"
)

// Pool reward modes.
const (
	RewardRun         = "run" // 1 if the run succeeded, else 0
	RewardScore       = "score"
	RewardWinner      = "winner"
	RewardPromoted    = "promoted"
	RewardImprovement = "improvement"
	RewardVerified    = "verified"
)

// DecisionReward needs an accepted, independently verified candidate.
func DecisionReward(r string) bool {
	return r == RewardPromoted || r == RewardImprovement || r == RewardVerified
}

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
	if a.Harness != "" || a.Model != "" || len(a.Args) > 0 || a.Workdir != "" || len(a.Env) > 0 || a.Timeout != 0 || len(a.Repos) > 0 {
		return fmt.Errorf("agent %s: a pool cannot set harness, model, args, workdir, env, timeout or repos (set them on its members)", name)
	}
	if !reflect.ValueOf(a.Policy).IsZero() {
		return fmt.Errorf("agent %s: a pool cannot set access, commands, limits, isolate, effort, protect, env_pass or memory (set them on its members)", name)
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
	if r := a.PoolReward(); r != RewardRun && r != RewardScore && r != RewardWinner && !DecisionReward(r) {
		return fmt.Errorf("agent %s: unknown reward %q (want run, score, winner, promoted, verified or improvement)", name, a.Reward)
	}
	if a.RewardObjective != "" && a.Reward != RewardScore {
		return fmt.Errorf("agent %s: reward_objective requires reward: score", name)
	}
	if len(a.RewardRange) > 0 {
		if a.Reward != RewardScore && a.Reward != RewardImprovement && a.Reward != RewardVerified {
			return fmt.Errorf("agent %s: reward_range requires a numeric reward", name)
		}
		if r := a.RewardRange; len(r) > 0 && (len(r) != 2 || !(r[0] < r[1]) || math.IsInf(r[1]-r[0], 0)) {
			return fmt.Errorf("agent %s: reward_range requires two finite ascending bounds", name)
		}
	}
	if math.IsNaN(a.Epsilon) || a.Epsilon < 0 || a.Epsilon > 1 {
		return fmt.Errorf("agent %s: epsilon must be in [0,1]", name)
	}
	if math.IsNaN(a.CostWeight) || math.IsInf(a.CostWeight, 0) || a.CostWeight < 0 || a.MinPulls < 0 {
		return fmt.Errorf("agent %s: cost_weight and min_pulls must not be negative", name)
	}
	return nil
}

// checkNotPool rejects pool-only keys on a concrete agent.
func (a Agent) checkNotPool(name string) error {
	if a.ByTask || a.Strategy != "" || a.Epsilon != 0 || a.Sticky != nil || a.RewardObjective != "" || a.RewardRange != nil || a.Reward != "" || a.CostWeight != 0 || a.MinPulls != 0 {
		return fmt.Errorf("agent %s: strategy, epsilon, sticky, reward, cost_weight and min_pulls only apply to pools", name)
	}
	return nil
}
