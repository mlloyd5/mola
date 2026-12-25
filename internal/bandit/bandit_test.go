package bandit

import (
	"math"
	"math/rand"
	"testing"
)

func simulate(t *testing.T, strategy string, rounds int) map[string]int {
	t.Helper()
	rng := rand.New(rand.NewSource(42))
	rates := []float64{0.2, 0.5, 0.8}
	names := []string{"low", "mid", "high"}
	pulls := make([]int, 3)
	sums := make([]float64, 3)
	counts := map[string]int{}
	for r := 0; r < rounds; r++ {
		arms := make([]ArmStats, 3)
		for i := range arms {
			arms[i] = NewArmStats(names[i], pulls[i], sums[i], 0)
		}
		pick := Choose(strategy, arms, Options{Epsilon: 0.1, MinPulls: 1}, rng)
		i := map[string]int{"low": 0, "mid": 1, "high": 2}[pick]
		pulls[i]++
		if rng.Float64() < rates[i] {
			sums[i]++
		}
		counts[pick]++
	}
	return counts
}

func TestConvergence(t *testing.T) {
	for _, s := range []string{Thompson, UCB, Epsilon} {
		c := simulate(t, s, 500)
		if c["high"] <= 250 {
			t.Errorf("%s: best arm got %d/500 pulls (%v)", s, c["high"], c)
		}
	}
}

func TestDeterministic(t *testing.T) {
	a, b := simulate(t, Thompson, 200), simulate(t, Thompson, 200)
	for k := range a {
		if a[k] != b[k] {
			t.Fatalf("not deterministic: %v vs %v", a, b)
		}
	}
}

func TestMinPullsAndRoundRobin(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	arms := []ArmStats{NewArmStats("a", 2, 2, 0), NewArmStats("b", 1, 1, 0), NewArmStats("c", 0, 0, 1)}
	// Counting pending pulls: a=2, b=1, c=0+1.
	if got := Choose(Thompson, arms, Options{MinPulls: 2}, rng); got != "b" {
		t.Fatalf("min_pulls 2: got %s, want b (first under-sampled in order)", got)
	}
	if got := Choose(RoundRobin, arms, Options{}, rng); got != "b" {
		t.Fatalf("round robin: got %s, want b (tie with c broken by order)", got)
	}
	if got := Choose(RoundRobin, nil, Options{}, rng); got != "" {
		t.Fatalf("empty: got %q", got)
	}
}

func TestUCBPicksUnpulledFirst(t *testing.T) {
	arms := []ArmStats{NewArmStats("a", 5, 5, 0), NewArmStats("b", 0, 0, 0)}
	if got := Choose(UCB, arms, Options{}, rand.New(rand.NewSource(1))); got != "b" {
		t.Fatalf("got %s", got)
	}
}

func TestEpsilonGreedyExploits(t *testing.T) {
	arms := []ArmStats{NewArmStats("a", 10, 2, 0), NewArmStats("b", 10, 8, 0)}
	if got := Choose(Epsilon, arms, Options{Epsilon: 0}, rand.New(rand.NewSource(1))); got != "b" {
		t.Fatalf("got %s", got)
	}
}

func TestGammaAndBetaMeans(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for _, shape := range []float64{0.5, 1, 3.5, 20} {
		sum := 0.0
		n := 20000
		for i := 0; i < n; i++ {
			sum += Gamma(rng, shape)
		}
		if m := sum / float64(n); math.Abs(m-shape)/shape > 0.05 {
			t.Errorf("Gamma(%g) mean %g", shape, m)
		}
	}
	sum := 0.0
	for i := 0; i < 20000; i++ {
		sum += Beta(rng, 2, 6)
	}
	if m := sum / 20000; math.Abs(m-0.25) > 0.01 {
		t.Errorf("Beta(2,6) mean %g, want 0.25", m)
	}
}

func TestStatsClamp(t *testing.T) {
	a := NewArmStats("x", 4, -1, 0)
	if a.Successes != 0 || a.Failures != 4 || a.PosteriorMean() != 1.0/6 {
		t.Fatalf("%+v", a)
	}
}

// Tries that gave no result say nothing about how good an arm is, but they
// must not keep a strategy on it.
func TestUnsettledTries(t *testing.T) {
	arm := func(name string, pulls int, reward float64, unsettled int) ArmStats {
		a := NewArmStats(name, pulls, reward, 0)
		a.Unsettled = unsettled
		return a
	}
	for _, c := range []struct {
		strategy string
		arms     []ArmStats
		want     string
	}{
		{Thompson, []ArmStats{arm("a", 0, 0, 1), arm("b", 0, 0, 0)}, "b"}, // min_pulls
		{RoundRobin, []ArmStats{arm("a", 0, 0, 2), arm("b", 1, 1, 0)}, "b"},
		{UCB, []ArmStats{arm("a", 0, 0, 1), arm("b", 1, 1, 0)}, "b"},
		{UCB, []ArmStats{arm("a", 0, 0, 2), arm("b", 0, 0, 1)}, "b"},
		{Epsilon, []ArmStats{arm("a", 0, 0, 3), arm("b", 2, 0, 0)}, "b"},
		{Epsilon, []ArmStats{arm("a", 0, 0, 3), arm("b", 2, -1, 0)}, "b"},
		{Epsilon, []ArmStats{arm("a", 0, 0, 2), arm("b", 0, 0, 1)}, "b"},
		{Epsilon, []ArmStats{arm("a", 3, 3, 2), arm("b", 2, 0, 0)}, "a"},
		{Epsilon, []ArmStats{arm("a", 2, 0, 0), arm("b", 0, 0, 1)}, "b"}, // a only fails, so b gets another chance
		{Epsilon, []ArmStats{arm("a", 0, 0, 1), arm("b", 1, 1, 0)}, "b"},
		{Epsilon, []ArmStats{arm("a", 0, 0, 1), arm("b", 2, 2, 0)}, "a"}, // another chance after 2 others
		{Epsilon, []ArmStats{arm("a", 0, 0, 2), arm("b", 3, 3, 0)}, "b"},
		{Epsilon, []ArmStats{arm("a", 0, 0, 2), arm("b", 4, 4, 0)}, "a"}, // then after 4
		{Epsilon, []ArmStats{arm("a", 5, 0, 0), arm("b", 2, 0, 0)}, "a"}, // equals with results keep their order
		{UCB, []ArmStats{arm("a", 0, 0, 3), arm("b", 3, -3, 0)}, "a"},
		{UCB, []ArmStats{arm("a", 0, 0, 4), arm("b", 3, -3, 0)}, "b"},
	} {
		if got := Choose(c.strategy, c.arms, Options{MinPulls: 1}, rand.New(rand.NewSource(1))); got != c.want {
			t.Errorf("%s %+v: got %s, want %s", c.strategy, c.arms, got, c.want)
		}
	}
}
