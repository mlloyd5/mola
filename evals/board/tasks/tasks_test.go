package tasks

import (
	"strings"
	"testing"
)

// A rule that changes nothing in the tests can't be scored, and one that no
// sample shows can't be found.
func TestEachRuleShowsAndCounts(t *testing.T) {
	for _, task := range All {
		if len(task.Commands) != 9 {
			t.Error(task.Name, "has", len(task.Commands), "commands")
		}
		cases, samples := task.Cases(1, 24), task.Samples(1)
		for _, c := range task.Commands {
			for _, rule := range c.Rules {
				off, scored, shown := Off{rule: true}, 0, false
				for _, x := range cases {
					if x.Command == c.Name && c.Run(x.In, off) != x.Want {
						scored++
					}
				}
				for name, in := range samples {
					shown = shown || (task.Name == "ledger" || strings.HasPrefix(name, c.Name+"-")) && c.Run(in, off) != c.Run(in, nil)
				}
				if scored == 0 || scored > 20 || !shown {
					t.Errorf("%s %s: without rule %s, %d of 24 tests fail; shown in a sample: %v", task.Name, c.Name, rule, scored, shown)
				}
			}
		}
	}
}

func TestCasesAreTheSameEachTime(t *testing.T) {
	a, b := ledger.Cases(7, 5), ledger.Cases(7, 5)
	for i := range a {
		if a[i] != b[i] {
			t.Fatal(i)
		}
	}
}
