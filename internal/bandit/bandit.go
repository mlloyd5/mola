// Package bandit holds the pure multi-armed bandit algorithms used by agent
// pools. Everything is deterministic given the *rand.Rand passed in.
package bandit

import (
	"cmp"
	"math"
	"math/rand"
	"slices"
)

// Strategies.
const (
	Thompson   = "thompson"
	UCB        = "ucb"
	Epsilon    = "epsilon"
	RoundRobin = "round_robin"
)

// Strategies lists the valid strategy names; the first is the default.
var Strategies = []string{Thompson, UCB, Epsilon, RoundRobin}

// ArmStats summarizes the settled history of one arm. Rewards may be
// fractional (in [0,1] normally; cost penalties can push them lower).
type ArmStats struct {
	Arm       string
	Pulls     int     // settled pulls
	RewardSum float64 // sum of settled rewards
	Successes float64 // RewardSum clamped to [0, Pulls]
	Failures  float64 // Pulls - Successes
	Pending   int     // in-flight pulls not yet settled (round robin / min_pulls only)
	Unsettled int     // pulls that ended without a reward; they count as tries only
	Waiting   int     // those of them that won, and get a reward once promoted
}

// NewArmStats fills Successes and Failures from pulls and rewardSum.
func NewArmStats(arm string, pulls int, rewardSum float64, pending int) ArmStats {
	s := math.Max(0, math.Min(rewardSum, float64(pulls)))
	return ArmStats{Arm: arm, Pulls: pulls, RewardSum: rewardSum, Successes: s, Failures: float64(pulls) - s, Pending: pending}
}

// tries counts every pull, also those without a reward. An arm that never gives
// one must not hold up the others.
func (a ArmStats) tries() int { return a.Pulls + a.Pending + a.Unsettled }

// Mean is the empirical mean reward (0 when never pulled).
func (a ArmStats) Mean() float64 {
	if a.Pulls == 0 {
		return 0
	}
	return a.RewardSum / float64(a.Pulls)
}

// PosteriorMean is the mean of the Beta(1+s, 1+f) posterior Thompson samples.
func (a ArmStats) PosteriorMean() float64 {
	return (1 + a.Successes) / (2 + a.Successes + a.Failures)
}

// Options tune Choose.
type Options struct {
	Epsilon  float64 // exploration rate for epsilon-greedy
	MinPulls int     // arms with fewer tries are tried first, in order
}

// Choose picks an arm. arms must be in config order (it breaks ties). It
// returns "" only when arms is empty. Unknown strategies fall back to Thompson.
func Choose(strategy string, arms []ArmStats, opts Options, rng *rand.Rand) string {
	if len(arms) == 0 {
		return ""
	}
	for _, a := range arms {
		if a.tries() < opts.MinPulls {
			return a.Arm
		}
	}
	switch strategy {
	case RoundRobin:
		return leastTried(arms)
	case UCB:
		total := 0
		for _, a := range arms {
			if a.Pulls+a.Unsettled == 0 {
				return a.Arm
			}
			total += a.Pulls + a.Unsettled
		}
		return argmax(arms, func(a ArmStats) float64 {
			return a.Mean() + math.Sqrt(2*math.Log(float64(total))/float64(a.Pulls+a.Unsettled))
		})
	case Epsilon:
		if rng.Float64() < opts.Epsilon {
			return arms[rng.Intn(len(arms))].Arm
		}
		// Leave out arms that were tried and have no mean yet, but not winners.
		known := slices.DeleteFunc(slices.Clone(arms), func(a ArmStats) bool { return a.Pulls == 0 && a.Unsettled > 0 && a.Waiting == 0 })
		if len(known) == 0 {
			return leastTried(arms)
		}
		return slices.MaxFunc(known, func(a, b ArmStats) int {
			return cmp.Or(cmp.Compare(a.Mean(), b.Mean()), cmp.Compare(a.Waiting, b.Waiting))
		}).Arm
	default: // Thompson
		return argmax(arms, func(a ArmStats) float64 {
			return Beta(rng, 1+a.Successes, 1+a.Failures)
		})
	}
}

// leastTried returns the first arm with the fewest tries.
func leastTried(arms []ArmStats) string {
	return argmax(arms, func(a ArmStats) float64 { return -float64(a.tries()) })
}

// argmax returns the first arm with the highest value.
func argmax(arms []ArmStats, f func(ArmStats) float64) string {
	best, bv := 0, math.Inf(-1)
	for i, a := range arms {
		if v := f(a); v > bv {
			best, bv = i, v
		}
	}
	return arms[best].Arm
}

// Beta samples Beta(a, b) as X/(X+Y) with X~Gamma(a), Y~Gamma(b).
func Beta(rng *rand.Rand, a, b float64) float64 {
	x := Gamma(rng, a)
	y := Gamma(rng, b)
	if x+y == 0 {
		return 0.5
	}
	return x / (x + y)
}

// Gamma samples Gamma(shape, 1) with Marsaglia and Tsang's method.
func Gamma(rng *rand.Rand, shape float64) float64 {
	if shape <= 0 {
		return 0
	}
	if shape < 1 {
		// Boost: Gamma(a) = Gamma(a+1) * U^(1/a).
		return Gamma(rng, shape+1) * math.Pow(rng.Float64(), 1/shape)
	}
	d := shape - 1.0/3
	c := 1 / math.Sqrt(9*d)
	for {
		x := rng.NormFloat64()
		v := 1 + c*x
		if v <= 0 {
			continue
		}
		v = v * v * v
		u := rng.Float64()
		if u < 1-0.0331*x*x*x*x {
			return d * v
		}
		if math.Log(u) < 0.5*x*x+d*(1-v+math.Log(v)) {
			return d * v
		}
	}
}
