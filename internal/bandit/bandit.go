// Package bandit holds the pure multi-armed bandit algorithms used by agent
// pools. Everything is deterministic given the *rand.Rand passed in.
package bandit

import (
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
	Unsettled int     // pulls that ended without a result; they count as tries only
}

// NewArmStats fills Successes and Failures from pulls and rewardSum.
func NewArmStats(arm string, pulls int, rewardSum float64, pending int) ArmStats {
	s := math.Max(0, math.Min(rewardSum, float64(pulls)))
	return ArmStats{Arm: arm, Pulls: pulls, RewardSum: rewardSum, Successes: s, Failures: float64(pulls) - s, Pending: pending}
}

// tries also counts pulls without a result. An arm that never gives one must
// not hold up the others.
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
	Epsilon float64 // exploration rate for epsilon-greedy
	// Arms with fewer pulls, settled or pending, are tried first, in order. After
	// n pulls without a result, an arm waits for 2^n tries of the others.
	MinPulls int
}

// Choose picks an arm. arms must be in config order (it breaks ties). It
// returns "" only when arms is empty. Unknown strategies fall back to Thompson.
func Choose(strategy string, arms []ArmStats, opts Options, rng *rand.Rand) string {
	if len(arms) == 0 {
		return ""
	}
	tries := 0
	for _, a := range arms {
		tries += a.tries()
	}
	for _, a := range arms {
		if a.Pulls+a.Pending < opts.MinPulls && (a.Unsettled == 0 || tries-a.tries() >= 1<<min(a.Unsettled, 30)) {
			return a.Arm
		}
	}
	switch strategy {
	case RoundRobin:
		return leastTried(arms)
	case UCB:
		total, value := 0, values(arms)
		for _, a := range arms {
			if a.Pulls+a.Unsettled == 0 {
				return a.Arm
			}
			total += a.Pulls + a.Unsettled
		}
		return argmax(arms, func(a ArmStats) float64 {
			return value(a) + math.Sqrt(2*math.Log(float64(total))/float64(a.Pulls+a.Unsettled))
		})
	case Epsilon:
		if rng.Float64() < opts.Epsilon {
			return arms[rng.Intn(len(arms))].Arm
		}
		value, high := values(arms), math.Inf(-1)
		for _, a := range arms {
			high = max(high, value(a))
		}
		best := slices.DeleteFunc(slices.Clone(arms), func(a ArmStats) bool { return value(a) < high })
		// Pulls without a result don't change a mean, so equals take turns.
		if slices.ContainsFunc(best, func(a ArmStats) bool { return a.Unsettled > 0 }) {
			return leastTried(best)
		}
		return best[0].Arm
	default: // Thompson
		return argmax(arms, func(a ArmStats) float64 {
			return Beta(rng, 1+a.Successes, 1+a.Failures)
		})
	}
}

// values returns the mean of an arm. One that was tried without any result
// counts as 0, but as no better than the worst of the others.
func values(arms []ArmStats) func(ArmStats) float64 {
	low := 0.0
	for _, a := range arms {
		low = min(low, a.Mean())
	}
	return func(a ArmStats) float64 {
		if a.Pulls == 0 && a.Unsettled > 0 {
			return low
		}
		return a.Mean()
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
