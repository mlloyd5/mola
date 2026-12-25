package harness

import (
	"strings"
	"testing"
)

func TestRedirect(t *testing.T) {
	for _, c := range []struct {
		harness, args string
		env           map[string]string
		want          string
	}{
		{"claude-code", "--verbose", map[string]string{"X": "y"}, ""},
		{"claude-code", "", map[string]string{"ANTHROPIC_BASE_URL": "https://example.invalid"}, "ANTHROPIC_BASE_URL in env"},
		{"claude-code", "", map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1"}, "CLAUDE_CODE_USE_BEDROCK in env"},
		{"claude-code", "", map[string]string{"CLAUDE_CODE_USE_ANTHROPIC_AWS": "1"}, "CLAUDE_CODE_USE_ANTHROPIC_AWS in env"},
		{"claude-code", "", map[string]string{"CLAUDE_CODE_USE_POWERSHELL_TOOL": "1"}, ""},
		{"claude-code", "", map[string]string{"CLAUDE_CODE_USE_VERTEX": "0", "ANTHROPIC_BASE_URL": ""}, ""},
		{"claude-code", `--settings {"env":{"ANTHROPIC_BASE_URL":"x"}}`, nil, "ANTHROPIC_BASE_URL in args"},
		{"codex", "-c model_verbosity=low --search", map[string]string{"ANTHROPIC_BASE_URL": "x"}, ""},
		{"codex", "-c model_provider=openrouter --oss", nil, "-c model_provider in args"},
		{"codex", "-cmodel_providers.mine.base_url=x", nil, "-c model_providers.mine.base_url in args"},
		{"codex", "--config=openai_base_url=x", nil, "-c openai_base_url in args"},
		{"codex", "-c chatgpt_base_url=x", nil, "-c chatgpt_base_url in args"},
		{"codex", "--oss", nil, "--oss in args"},
		{"codex", "--local-provider=ollama", nil, "--local-provider in args"},
		{"codex", "-p ci", nil, "--profile in args"},
		{"codex", "--remote ws://x", nil, "--remote in args"},
		{"antigravity", "", map[string]string{"GOOGLE_GEMINI_BASE_URL": "https://example.invalid"}, "GOOGLE_GEMINI_BASE_URL in env"},
		{"antigravity", "", map[string]string{"GOOGLE_GEMINI_BASE_URL": "", "AGY_ADC_AUTH": "true"}, ""},
		{"pi", "--oss", map[string]string{"ANTHROPIC_BASE_URL": "x"}, ""},
	} {
		if got := Redirect(c.harness, strings.Fields(c.args), c.env); got != c.want {
			t.Errorf("%s %s %v: %q, want %q", c.harness, c.args, c.env, got, c.want)
		}
	}
}
