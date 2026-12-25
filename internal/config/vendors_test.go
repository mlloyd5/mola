package config

import (
	"strings"
	"testing"
)

func TestVendors(t *testing.T) {
	const agents = "agents:\n  a: {harness: claude-code}\n  b: {harness: codex}\n  c: {harness: codex}\n"
	for _, c := range []struct {
		name, yaml string
		want       []string // parts of the error; none means it loads
	}{
		{"default", "agents: {a: {harness: claude-code}}\n", nil},
		{"codex without vendors", agents, []string{"agent b: harness codex sends code and prompts to openai; agent c:", "add this line to mola.yaml:\n\nvendors: [anthropic, openai]\n"}},
		{"codex alone in vendors", "vendors: [openai]\n" + agents, []string{"agent a: harness claude-code", "change vendors in mola.yaml to:\n\nvendors: [openai, anthropic]\n"}},
		{"both", "vendors: [anthropic, openai]\n" + agents, nil},
		{"none allowed", "vendors: []\nagents: {a: {harness: claude-code}}\n", []string{"vendors: [anthropic]"}},
		{"typo", "vendors: [open-ai]\n", []string{`unknown vendor "open-ai" (want some of anthropic, openai, google)`}},
		// Mola can't tell where these send anything, or they send nothing.
		{"unknown vendors", "vendors: []\nharnesses: {mine: {command: [cat]}}\nagents: {a: {harness: pi}, b: {harness: opencode}, c: {harness: echo}, d: {harness: mine}}\n", nil},
		// It may go elsewhere, but Mola can't tell, so openai must be allowed.
		{"antigravity", "agents: {b: {harness: antigravity, model: gemini-4-neon-high, access: read}}\n", []string{"sends code and prompts to google", "vendors: [anthropic, google]"}},
		{"codex with another provider", "agents: {b: {harness: codex, args: [--profile, ci]}}\n", []string{"vendors: [anthropic, openai]"}},
		{"custom command named codex", "harnesses: {codex: {command: [cat]}}\nagents: {b: {harness: codex}}\n", nil},
	} {
		_, err := project(t, c.yaml, nil)
		if (err == nil) != (c.want == nil) {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		for _, want := range c.want {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %q is missing in\n%v", c.name, want, err)
			}
		}
	}
	// Following the advice must work.
	if _, err := project(t, agents+"vendors: [anthropic, openai]\n", nil); err != nil {
		t.Error(err)
	}
}

func TestPrices(t *testing.T) {
	const vendors = "vendors: [openai]\n"
	p, err := project(t, vendors+`
prices:
  gpt-a: {in: 2, out: 10, cache_read: 0.5, cache_write: 4}
  gpt-b: {in: 2, out: 10}
harnesses: {mine: {command: [cat]}}
agents:
  a: {harness: codex, model: gpt-a}
  b: {harness: codex, model: gpt-b}
  c: {harness: codex, model: gpt-c}
  d: {harness: mine, model: gpt-a}
  e: {harness: pi, model: gpt-a}
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Price(p.Agents["a"]); got == nil || got.In != 2 || got.Out != 10 || got.CacheRead != 0.5 || got.CacheWrite != 4 {
		t.Errorf("%+v", got)
	}
	if got := p.Price(p.Agents["b"]); got == nil || got.CacheRead != 2 || got.CacheWrite != 2.5 {
		t.Errorf("without prices, reading the cache costs what input does and writing a quarter more: %+v", got)
	}
	for name, unpriced := range map[string]bool{"a": false, "b": false, "c": true, "d": true, "e": false} {
		if p.Unpriced(p.Agents[name]) != unpriced {
			t.Errorf("%s: unpriced is not %t", name, unpriced)
		}
	}
	for _, name := range []string{"c", "d", "e"} {
		if p.Price(p.Agents[name]) != nil {
			t.Errorf("%s has a price", name)
		}
	}
	for yaml, want := range map[string]string{
		"prices: {m: {in: 1}}\n":                                           "needs in and out",
		"prices: {m: {in: 1, out: -1}}\n":                                  "aren't negative",
		"prices: {m: {in: .nan, out: 1}}\n":                                "aren't negative",
		"prices: {m: {in: 1, out: 1, cache_read: .inf}}\n":                 "finite",
		"prices: {m: {input: 1, out: 1}}\n":                                "input",
		"prices: {m: {in: 1, out: 1}}\nagents: {a: {harness: codex}}\n":    "agent a: set model",
		"prices: {m: {in: 1, out: 1}}\nagents: {a: {harness: opencode}}\n": "",
	} {
		_, err := project(t, vendors+yaml, nil)
		if (err == nil) != (want == "") || (err != nil && !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v", yaml, err)
		}
	}
}

func TestUnpricedWarnings(t *testing.T) {
	const yaml = `
vendors: [anthropic, openai]
prices: {gpt-a: {in: 1, out: 1}}
harnesses: {mine: {command: [cat]}}
agents:
  priced: {harness: codex, model: gpt-a}
  typo: {harness: codex, model: gpt-aa}
  custom: {harness: mine}
  claude: {harness: claude-code}
  any: {pool: [claude, typo]}
`
	const steps = "steps:\n  a: {agent: priced, prompt: hi}\n  b: {agent: any, prompt: hi}\n  c: {agent: custom, prompt: hi}\n  d: {agent: typo, prompt: hi}\n"
	p, err := project(t, yaml, map[string]string{"capped": "limits: {max_cost_usd: 1}\n" + steps, "free": steps})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(p.UnpricedWarnings(), "\n")
	if strings.Count(got, "max_cost_usd") != 2 || !strings.Contains(got, `capped: max_cost_usd counts calls by typo as $0, because codex doesn't report what they cost; add "gpt-aa" to prices`) ||
		!strings.Contains(got, "calls by custom as $0") || strings.Contains(got, "free:") {
		t.Fatal(got)
	}
}
