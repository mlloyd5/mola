package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func wantWarnings(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	ok := len(got) == len(want)
	for i := 0; ok && i < len(got); i++ {
		ok = strings.Contains(got[i], want[i])
	}
	if !ok {
		t.Errorf("%s: got %q, want %q", what, got, want)
	}
}

func TestStepWarnings(t *testing.T) {
	p, err := load(t, `steps:
  sh: {shell: "true", goal: ">= 1", workdir: x, then: done, next: g}
  g: {gate: "true", then: done, else: done, next: done, plateau: done}
  pr: {agent: a, prompt: x, workdir: ., else: done, patience: 2, regress: done}
  par: {parallel: {agent: a, prompt: x, count: 2, select: vote, quorum: 2, workdir: .}, else: done, minimize: true}
  sc: {score: echo 1, goal: ">= 1", minimize: true, patience: 1, then: done, else: done, regress: done, plateau: done}
`)
	if err != nil {
		t.Fatal(err)
	}
	wantWarnings(t, "keys", p.StepWarnings(),
		"f: step sh: workdir has no effect in a shell step; its command runs in the project directory",
		"f: step sh: goal has no effect in a shell step; only in a score step",
		"f: step sh: then has no effect in a shell step; only in a gate or score step",
		"f: step g: next has no effect in a gate step; it goes where then and else say",
		"f: step g: plateau has",
		"f: step pr: patience has", "f: step pr: else has", "f: step pr: regress has",
		"f: step par: minimize has no effect in a parallel step; write it inside parallel")
}

func TestRetryWarnings(t *testing.T) {
	const after = "agent: a, prompt: x, after: [{name: h, run: ./t, retries: 2}, {name: i, run: ./t}]"
	for _, c := range []struct{ name, flow, want string }{
		{"enough", "limits: {max_steps: 4}\nsteps:\n  s: {" + after + ", next: t}\n  t: {shell: x}\n", ""},
		{"too few", "limits: {max_steps: 3}\nsteps:\n  s: {" + after + ", next: t}\n  t: {shell: x}\n", "f: max_steps 3 leaves no room for all retries: the shortest run takes 4 steps if its hooks use them; set at least 4"},
		{"too few without retries", "limits: {max_steps: 1}\nsteps:\n  s: {shell: x, next: t}\n  t: {shell: x}\n", ""},
		{"two steps with retries", "limits: {max_steps: 5}\nsteps:\n  s: {" + after + ", next: t}\n  t: {" + after + "}\n", "takes 6 steps"},
		{"a long way round", "limits: {max_steps: 5}\nsteps:\n  s: {gate: x, then: t, else: a}\n  a: {shell: x, next: b}\n  b: {shell: x, next: t}\n  t: {" + after + "}\n", ""},
		{"beside the shortest way", "limits: {max_steps: 4}\nsteps:\n  s: {gate: x, then: done, else: t}\n  t: {" + after + ", next: u}\n  u: {shell: x}\n", "the shortest run through step t takes 5 steps"},
		// t comes twice on the way through u, with its retries only once.
		{"twice in a loop", "limits: {max_steps: 6}\nsteps:\n  t: {" + after + ", next: g}\n  g: {gate: x, then: done, else: u}\n  u: {shell: x, next: t}\n", ""},
		{"ends on a plateau", "limits: {max_steps: 3}\nsteps:\n  t: {" + after + ", next: m}\n  m: {score: x, patience: 1, then: t, else: t}\n", "takes 4 steps"},
		{"never ends well", "limits: {max_steps: 3}\nsteps:\n  t: {" + after + ", next: fail}\n", ""},
		{"max_visits allows one", "limits: {max_steps: 2}\nsteps:\n  t: {agent: a, prompt: x, max_visits: 2, after: [{name: h, run: ./t, retries: 1}, {name: i, run: ./t, retries: 1}]}\n", ""},
	} {
		p, err := load(t, c.flow)
		if err != nil {
			t.Fatal(c.name, err)
		}
		var want []string
		if c.want != "" {
			want = []string{c.want}
		}
		wantWarnings(t, c.name, p.RetryWarnings(), want...)
	}
}

func TestPoolWarnings(t *testing.T) {
	for _, c := range []struct {
		pool string
		want []string
	}{
		{"{pool: [a, b], strategy: epsilon, epsilon: 0.1, cost_weight: 1}", nil},
		{"{pool: [a, b], strategy: epsilon, epsilon: 0}", nil}, // on purpose
		{"{pool: [a, b], strategy: epsilon}", []string{"agent p: strategy epsilon without epsilon only picks the member with the best mean"}},
		{"{pool: [a, b], epsilon: 0.1}", []string{"agent p: epsilon has no effect with strategy thompson"}},
		{"{pool: [a, b], reward: score, reward_objective: m}", nil},
		{"{pool: [a, b], reward: score, reward_objective: nope}", []string{"agent p: reward_objective nope is no score step"}},
		{"{pool: [a, b], reward: score, reward_objective: s}", []string{"agent p: reward_objective s is no score step"}},
		{"{pool: [a, c, x, y], cost_weight: 1}", []string{"doesn't report what c costs, so its calls never give a result; remove cost_weight", `what x costs, so its calls never give a result; add "m" to prices`}},
		{"{pool: [a, c, x, y]}", nil},
	} {
		p, err := project(t, "vendors: [openai]\nprices: {n: {in: 1, out: 1}}\nharnesses: {cat: {command: [cat]}}\nagents:\n  a: {harness: echo}\n  b: {harness: echo}\n  c: {harness: cat}\n  x: {harness: codex, model: m}\n  y: {harness: codex, model: n}\n  p: "+c.pool+"\n",
			map[string]string{"f": "steps:\n  s: {agent: p, prompt: x, next: m}\n  m: {score: echo 1, then: done, else: done}\n", "other": "steps:\n  s: {shell: x}\n"})
		if err != nil {
			t.Fatal(c.pool, err)
		}
		wantWarnings(t, c.pool, p.PoolWarnings(), c.want...)
	}
}

func TestTriggerWarnings(t *testing.T) {
	for command, want := range map[string][]string{
		"./there.sh":              nil,
		"sh there.sh --all":       nil,
		"gh pr list | jq .":       nil,
		"./gone.sh":               {"f: trigger: ./gone.sh doesn't exist"},
		"sh gone.sh":              {"f: trigger: gone.sh doesn't exist"},
		`"$HOME/bin/anywhere.sh"`: nil,
		"nice -n 5 ./gone.sh":     {"f: trigger: ./gone.sh doesn't exist"},
		"cd sub && ./gone.sh":     {"f: trigger: ./gone.sh doesn't exist"},
		"cd sub && ./x.sh":        nil,
		// The script can be there when its turn comes.
		"for f in x; do sh sub/$f.sh; done":                       nil,
		"for d in sub; do sh $d/x.sh; done":                       nil,
		"cd ../ext && ./x.sh":                                     nil,
		`cd "$HOME/tools" && ./x.sh`:                              nil,
		"cd ~/tools && ./x.sh":                                    nil,
		`cd "$(git rev-parse --show-toplevel)/scripts" && ./x.sh`: nil,
		"cd $(git rev-parse --show-toplevel)/scripts && ./x.sh":   nil,
		`[ -x sub/extra.sh ] && sub/extra.sh || echo "[]"`:        nil,
		"[ -d extra ] && extra/x.sh":                              nil,
		`printf "echo []" > .mola/g.sh; sh .mola/g.sh`:            nil,
	} {
		text, err := json.Marshal(command) // which is YAML too
		if err != nil {
			t.Fatal(err)
		}
		p, err := project(t, "", map[string]string{"f": "trigger: {type: script, command: " + string(text) + "}\nsteps:\n  s: {shell: x}\n"}, func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"there.sh", "sub/x.sh"} {
				if err := os.WriteFile(filepath.Join(dir, name), nil, 0o700); err != nil {
					t.Fatal(err)
				}
			}
		})
		if err != nil {
			t.Fatal(command, err)
		}
		wantWarnings(t, command, p.TriggerWarnings(), want...)
	}
}
