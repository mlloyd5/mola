package tasks

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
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
				if scored == 0 || scored > 22 || !shown {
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

// Workers try whatever they like, so no input may make a command hang, fail or
// print without end.
func TestOddInputsEnd(t *testing.T) {
	odd := []string{"", "\n", "\n\n\n", "0", "1", "-1", "2", "99999999999999999999", "-9223372036854775808", "999999999", "%", "=>", "=A>A", `\`, `"`, "|", "||||", "1|980132|1K|A|+", "1|000000|E%-|\"|", "$", "${", "$$$", "1 ", "-9 ,", "a b", "é", "1e999h", "v", "1.-", ",", "${city:/}", "${zone:a/b}", "${city/0}"}
	for _, task := range All {
		for i, c := range task.Commands {
			r := rand.New(rand.NewPCG(3, uint64(i)))
			done, last := make(chan error, 1), make(chan string, 1)
			go func() {
				var in string
				defer func() {
					if e := recover(); e != nil {
						done <- fmt.Errorf("%v on %q", e, in)
					}
				}()
				for range 3000 {
					l := strings.Split(c.Input(r, map[string]bool{c.Rules[r.IntN(len(c.Rules))]: true}), "\n")
					for range 1 + r.IntN(3) {
						l[r.IntN(len(l))] = pick(r, odd...)
					}
					l[0] = pick(r, l[0], pick(r, odd...))
					in = strings.Join(l, "\n")
					select {
					case <-last:
					default:
					}
					last <- in
					if n := len(c.Run(in, nil)); n > 100_000 {
						panic(fmt.Sprint(n, " bytes"))
					}
				}
				done <- nil
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("%s %s: %v", task.Name, c.Name, err)
				}
			case <-time.After(20 * time.Second):
				t.Fatalf("%s %s never ends on %q", task.Name, c.Name, <-last)
			}
		}
	}
}
