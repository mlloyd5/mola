package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
)

func agentProject(t *testing.T, yaml string) *config.Project {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mola.yaml"), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAgentsCommand(t *testing.T) {
	p := agentProject(t, `
vendors: [anthropic, openai, google]
prices: {gpt-x: {in: 1, out: 2}}
harnesses: {mine: {command: [cat]}}
agents:
  reviewer: {harness: claude-code, model: m1, access: read, limits: {turns: 30, usd: 2}, timeout: 45m, effort: high, protect: ["**/*_test.go"], env_pass: [OPENAI_API_KEY]}
  owner: {harness: claude-code, access: full, args: [--permission-mode, bypassPermissions, --token=hunter2secret], env: {API_TOKEN: hunter2secret}}
  opened: {harness: claude-code, access: edit, commands: [go test *], args: ['--settings={}', --mcp-config, x.json, --settings, y.json]}
  plain: {harness: codex, model: gpt-y}
  coder: {harness: codex, model: gpt-x, access: edit, args: [-c, mcp_servers.x.url=y]}
  google: {harness: antigravity, model: gemini-4-neon-high, access: read}
  own: {harness: mine}
  dry: {harness: echo}
  routed: {harness: claude-code, env: {ANTHROPIC_BASE_URL: "https://example.invalid/hunter2secret"}}
  local: {harness: codex, model: gpt-x, args: [-c, model_provider=mine]}
  both: {pool: [reviewer, plain]}
`)
	var out strings.Builder
	if err := cmdAgents(t.Context(), p, p.Secrets(), nil, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"both\n  pool of       reviewer, plain (thompson)\n",
		"runs          claude-code, m1\n  access        read\n  per call      30 turns, $2, 45m, effort high\n",
		"CLI gets      --tools Read,Grep,Glob --disallowedTools 'mcp__*' --permission-mode dontAsk --restricted --setting-sources '' --strict-mcp-config --max-turns 30 --max-budget-usd 2 --effort high\n",
		"hidden        other vendors' credentials, except OPENAI_API_KEY\n",
		"Mola checks   protected files: **/*_test.go\n",
		"your args     --permission-mode bypassPermissions ",
		"(set by you, not checked)\n",
		"not enforced  Mola passes no permission flags",
		"not enforced  --settings, --mcp-config in args can allow more than access and commands do, or run hooks\n",
		"plain\n  runs          codex, gpt-y\n  access        not set, so the CLI's defaults and args decide\n  per call      the step's timeout\n  sends to      openai\n  cost          unknown, so max_cost_usd counts it as $0\n  qualified     no: never checked live; mola doctor -live does that. This adapter follows Codex's documentation and has never run with the real CLI\n",
		"google\n  runs          antigravity, gemini-4-neon-high\n  access        read\n  per call      the step's timeout\n  sends to      google\n  cost          unknown, so max_cost_usd counts it as $0\n  CLI gets      --settings '{\"agentMode\":\"\",",
		"not enforced  other users of this machine can see the prompt in the process list",
		"This adapter follows Antigravity's documentation and has never run with the real CLI\n",
		"CLI gets      --ephemeral --sandbox workspace-write -c 'approval_policy=\"never\"' -c 'web_search=\"disabled\"'\n",
		"cost          estimated from its tokens and prices in mola.yaml\n",
		"not enforced  -c mcp_servers.x.url in args can allow more than access does, or run hooks\n",
		"not enforced  the sandbox keeps .git read-only, so this agent can't commit\n",
		"sends to      unknown vendor; it depends on how the command is set up\n  cost          unknown",
		"sends to      nobody; it calls no model\n",
		"sends to      anthropic\n",
		"sends to      unknown vendor; ANTHROPIC_BASE_URL in env can choose another one than anthropic\n",
		"sends to      unknown vendor; -c model_provider in args can choose another one than openai\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "hunter2secret") {
		t.Error("prints a secret")
	}
	out.Reset()
	if err := cmdAgents(t.Context(), p, p.Secrets(), []string{"plain"}, &out); err != nil || strings.Contains(out.String(), "reviewer") {
		t.Fatal(err, out.String())
	}
	if err := cmdAgents(t.Context(), p, p.Secrets(), []string{"nobody"}, &out); err == nil || !strings.Contains(err.Error(), "unknown agent") {
		t.Fatal(err)
	}
}

func TestValidateWarnsAboutLimits(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "flows"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"mola.yaml":    "agents:\n  r: {harness: echo, access: read}\n  p: {harness: echo, protect: [x]}\n  free: {harness: echo}\n",
		"flows/f.yaml": "steps:\n  a: {agent: r, prompt: hi}\n  b: {agent: p, prompt: hi}\n  c: {agent: free, prompt: hi}\n  d: {agent: r, prompt: hi, workdir: '{{ .Event.dir }}'}\n  e: {agent: free, prompt: hi, output: review, review_input: x}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stderr := captureStderr(t, func() {
		if err := run([]string{"-C", dir, "validate"}); err != nil {
			t.Fatal(err)
		}
	})
	if strings.Count(stderr, "warning:") != 3 || !strings.Contains(stderr, "f/e (free) works outside Git") || !strings.Contains(stderr, "f/a (r) works outside Git") || !strings.Contains(stderr, "only the control files") ||
		!strings.Contains(stderr, "f/b (p) works outside Git") || !strings.Contains(stderr, "its calls will fail") {
		t.Fatal(stderr)
	}
}

// What can never work is refused, but only here: the other flows still run.
func TestValidateChecksFlows(t *testing.T) {
	for _, c := range []struct{ flow, err, warning string }{
		{"trigger: {type: cron, schedule: nonsense}\nsteps:\n  s: {shell: x}\n", "flow bad: trigger: cron schedule", ""},
		{"steps:\n  s: {shell: '{{ .Event.x '}\n", "flow bad: step s: template: shell:1: unclosed action", ""},
		{"trigger: {type: script, command: ./gone.sh}\nsteps:\n  s: {shell: x}\n", "", "bad: trigger: ./gone.sh doesn't exist"},
		{"steps:\n  s: {shell: x, goal: '> 1'}\n", "", "goal has no effect in a shell step"},
		{"steps:\n  s: {shell: '{{ .Evnt }}'}\n", "", "shell reads .Evnt"},
		{"limits: {max_steps: 1}\nsteps:\n  s: {agent: a, prompt: x, after: [{name: h, run: x, retries: 1}]}\n", "", "set at least 2"},
		{"steps:\n  s: {agent: p, prompt: x}\n", "", "agent p: epsilon has no effect"},
	} {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "flows"), 0o700); err != nil {
			t.Fatal(err)
		}
		pool := ""
		if strings.Contains(c.flow, "agent: p") {
			pool = "  p: {pool: [a], epsilon: 0.5}\n"
		}
		for name, text := range map[string]string{"mola.yaml": "agents:\n  a: {harness: echo}\n" + pool, "flows/bad.yaml": c.flow, "flows/good.yaml": "steps:\n  s: {shell: 'true'}\n"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		var err error
		stderr := captureStderr(t, func() { err = run([]string{"-C", dir, "validate"}) })
		if c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) || c.err == "" && err != nil {
			t.Errorf("%s: %v", c.flow, err)
		}
		if n := strings.Count(stderr, "warning:"); !strings.Contains(stderr, c.warning) || c.warning != "" && n != 1 || c.warning == "" && n != 0 {
			t.Errorf("%s: %s", c.flow, stderr)
		}
		captureStderr(t, func() { err = run([]string{"-C", dir, "run", "good"}) })
		if err != nil {
			t.Errorf("%s: run good: %v", c.flow, err)
		}
	}
}

func captureStderr(t *testing.T, f func()) string {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = file
	defer func() { os.Stderr = old }()
	f()
	text, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}
