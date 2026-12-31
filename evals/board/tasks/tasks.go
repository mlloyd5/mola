// Package tasks has the programs that the workers of the comparison rebuild.
// Each has nine commands whose details are written down nowhere: the workers
// find them by trying the program. In ledger the commands share most of their
// rules, so what one worker finds helps the others. In tools each command has
// rules of its own.
package tasks

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
)

// Rules are what a program does beyond the obvious. Off leaves some out, which
// tests use to show that each rule matters.
type Off map[string]bool

type Command struct {
	Name, About string
	Run         func(in string, off Off) string
	// Input makes an input in which the named rules matter. Others may not.
	Input func(r *rand.Rand, rules map[string]bool) string
	Rules []string
}

type Task struct {
	Name, About string
	Commands    []Command
}

var All = []Task{ledger, tools}

func Find(name string) (Task, error) {
	for _, t := range All {
		if t.Name == name {
			return t, nil
		}
	}
	return Task{}, fmt.Errorf("no task %q", name)
}

type Case struct{ Command, In, Want string }

// Cases are inputs for each command with what the program prints. The first has
// no special rule in it, and later ones have up to five, so that a piece that
// misses a rule still passes some.
func (t Task) Cases(seed uint64, n int) []Case {
	var out []Case
	for i, c := range t.Commands {
		r := rand.New(rand.NewPCG(seed, uint64(i)))
		var left []string // each rule comes up once before any comes up again
		for k := range n {
			rules := map[string]bool{}
			for range min(k, 1+r.IntN(5)) {
				if len(left) == 0 {
					left = slices.Clone(c.Rules)
					r.Shuffle(len(left), func(i, j int) { left[i], left[j] = left[j], left[i] })
				}
				rules[left[0]] = true
				left = left[1:]
			}
			in := c.Input(r, rules)
			out = append(out, Case{c.Name, in, c.Run(in, nil)})
		}
	}
	return out
}

// Samples are inputs that the workers get, with every rule in some of them.
func (t Task) Samples(seed uint64) map[string]string {
	out := map[string]string{}
	for i, c := range t.Commands {
		r := rand.New(rand.NewPCG(seed, 1000+uint64(i)))
		rules := map[string]bool{}
		out[c.Name+"-1.txt"] = c.Input(r, rules)
		for _, name := range c.Rules {
			rules[name] = true
		}
		out[c.Name+"-2.txt"] = c.Input(r, rules)
		out[c.Name+"-3.txt"] = c.Input(r, rules)
	}
	return out
}

func lines(in string) []string {
	if in = strings.TrimRight(in, "\n"); in == "" {
		return nil
	}
	return strings.Split(in, "\n")
}

func perLine(f func(line string, off Off) string) func(string, Off) string {
	return func(in string, off Off) string {
		var b strings.Builder
		for _, l := range lines(in) {
			b.WriteString(f(l, off) + "\n")
		}
		return b.String()
	}
}

func pick[T any](r *rand.Rand, list ...T) T { return list[r.IntN(len(list))] }

// some makes n lines: plain ones, and at least two of each rule asked for.
func some(r *rand.Rand, n int, rules map[string]bool, plain func() string, special map[string]func() string) string {
	var out []string
	for range n {
		out = append(out, plain())
	}
	for _, name := range slices.Sorted(mapKeys(special)) {
		if rules[name] {
			out = append(out, special[name](), special[name]())
		}
	}
	r.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return strings.Join(out, "\n") + "\n"
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}
