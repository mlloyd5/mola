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
