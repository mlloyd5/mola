package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func project(t *testing.T, yaml string, flows map[string]string, prepare ...func(*testing.T, string)) (*Project, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "flows"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mola.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, text := range flows {
		if err := os.WriteFile(filepath.Join(dir, "flows", name+".yaml"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range prepare {
		f(t, dir)
	}
	return Load(dir)
}

func TestAgentLimits(t *testing.T) {
	p, err := project(t, `
agents:
  reviewer:
    harness: claude-code
    access: read
    limits: {turns: 30, usd: 2}
    effort: high
    protect: ["**/*_test.go"]
    env_pass: [OPENAI_API_KEY]
    memory: off
  builder: {harness: claude-code, access: edit, commands: ["go test *"], args: [--verbose]}
  plain: {harness: claude-code}
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := p.Agents["reviewer"]
	h := r.ForHarness()
	if h.Access != "read" || h.Turns != 30 || h.USD != 2 || !h.Isolate || h.Effort != "high" || r.Memory != "off" || !r.ReadOnly() || !r.Checked() {
		t.Errorf("%+v", h)
	}
	if b := p.Agents["builder"]; b.Isolated() || b.ReadOnly() || !b.Checked() {
		t.Errorf("%+v", b)
	}
	if a := p.Agents["plain"]; a.Isolated() || a.Checked() {
		t.Errorf("%+v", a)
	}
}

func TestAgentLimitErrors(t *testing.T) {
	for agent, want := range map[string]string{
		"{harness: claude-code, access: write}":                                     "none, read, edit or full",
		"{harness: claude-code, access: read, commands: [ls]}":                      "access: edit",
		"{harness: claude-code, access: edit, commands: ['a) Edit(*']}":             "without parentheses",
		"{harness: claude-code, access: edit, commands: ['']}":                      "commands",
		"{harness: claude-code, limits: {turns: 0}}":                                "limits.turns",
		"{harness: claude-code, limits: {usd: 0}}":                                  "limits.usd",
		"{harness: claude-code, limits: {usd: .nan}}":                               "limits.usd",
		"{harness: claude-code, limits: {turn: 3}}":                                 "turn",
		"{harness: claude-code, effort: extreme}":                                   "low, medium, high",
		"{harness: claude-code, protect: [/etc/x]}":                                 "relative to the workdir",
		"{harness: claude-code, protect: [../x]}":                                   "relative to the workdir",
		"{harness: claude-code, protect: [./x]}":                                    "relative to the workdir",
		"{harness: claude-code, env_pass: [A]}":                                     "env_pass needs access",
		"{harness: claude-code, access: read, env_pass: ['A=b']}":                   "not a variable name",
		"{harness: claude-code, memory: false}":                                     "on or off",
		"{harness: claude-code, access: read, args: [--permission-mode, plan]}":     "--permission-mode in args",
		"{harness: claude-code, effort: low, env: {CLAUDE_CODE_EFFORT_LEVEL: max}}": "CLAUDE_CODE_EFFORT_LEVEL",
		"{harness: codex, access: none}":                                            "harness codex can't enforce access: none: Codex always has a shell; use access: read",
		"{harness: codex, access: edit, commands: [ls]}":                            "harness codex can't enforce commands: ls",
		"{harness: codex, limits: {turns: 3}}":                                      "harness codex can't enforce limits.turns: 3: Codex has no such limit; use timeout",
		"{harness: codex, limits: {usd: 3}}":                                        "harness codex can't enforce limits.usd: 3",
		"{harness: codex, access: read, args: [--yolo]}":                            "--dangerously-bypass-approvals-and-sandbox in args contradicts",
		"{harness: pi, limits: {turns: 3}}":                                         "harness pi can't enforce limits.turns: 3",
		"{harness: opencode, isolate: false}":                                       "harness opencode can't enforce isolate: false",
		"{harness: mine, effort: high}":                                             "harness mine can't enforce effort: high",
		"{pool: [ok], access: read}":                                                "set them on its members",

		"{harness: antigravity, model: gemini-4-neon-high}":                                     "needs access: read",
		"{harness: antigravity, access: read}":                                                  "harness antigravity: model must be the full name of a Gemini model",
		"{harness: antigravity, model: claude-opus-5-5-high, access: read}":                     "not \"claude-opus-5-5-high\"",
		"{harness: antigravity, model: gemini-4-neon-high, access: none}":                       "harness antigravity can't enforce access: none",
		"{harness: antigravity, model: gemini-4-neon-high, access: edit}":                       "use access: read",
		"{harness: antigravity, model: gemini-4-neon-high, access: full}":                       "use access: read",
		"{harness: antigravity, model: gemini-4-neon, access: read, effort: high}":              "part of the model's name",
		"{harness: antigravity, model: gemini-4-neon-high, access: read, limits: {turns: 3}}":   "Antigravity has no such limit; use timeout",
		"{harness: antigravity, model: gemini-4-neon-high, access: read, args: [--mode, auto]}": "--mode in args",
	} {
		_, err := project(t, "vendors: [anthropic, openai, google]\nharnesses: {mine: {command: [cat]}}\nagents:\n  ok: {harness: echo}\n  a: "+agent+"\n", nil)
		if err == nil || !strings.Contains(err.Error(), "agent a: ") && !strings.Contains(err.Error(), "mola.yaml") || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", agent, err)
		}
	}
	if p, err := project(t, "vendors: [openai]\nagents:\n  a: {harness: codex, access: read, effort: high}\n", nil); err != nil || !p.Agents["a"].Isolated() {
		t.Error(err)
	}
	if p, err := project(t, "vendors: [google]\nagents:\n  a: {harness: antigravity, model: gemini-4-neon-high, access: read}\n  b: {harness: antigravity, model: gemini-4-neon-high, access: read, isolate: false}\n", nil); err != nil || !p.Agents["a"].Isolated() || p.Agents["b"].Isolated() {
		t.Error(err)
	}
	// Mola checks these itself, so any harness can have them.
	if _, err := project(t, "agents:\n  a: {harness: pi, protect: ['*_test.go'], memory: off}\n", nil); err != nil {
		t.Error(err)
	}
	if _, err := load(t, "memory: maybe\nsteps:\n  s: {shell: echo}\n"); err == nil || !strings.Contains(err.Error(), "on or off") {
		t.Error(err)
	}
	if p, err := load(t, "memory: off\nsteps:\n  s: {shell: echo}\n"); err != nil || p.Flows["f"].Memory != "off" {
		t.Error(err)
	}
}

const limited = `
agents:
  reader: {harness: claude-code, access: read}
  editor: {harness: claude-code, access: edit}
  plain: {harness: claude-code}
  elsewhere: {harness: claude-code, workdir: ../other}
  dry: {harness: echo}
  mixed: {pool: [reader, plain]}
`

func TestBranchesThatCannotBeToldApart(t *testing.T) {
	for _, c := range []struct {
		branches string
		refused  bool
	}{
		{"branches: [{agent: reader}, {agent: plain}]", true},
		{"branches: [{agent: editor}, {agent: editor}]", true},
		{"branches: [{agent: reader}, {agent: mixed}]", true},
		{"branches: [{agent: plain}, {agent: plain}]", false}, // as before
		{"branches: [{agent: reader}, {agent: reader}]", false},
		{"branches: [{agent: reader}, {agent: dry}]", false},
		{"branches: [{agent: reader}, {agent: elsewhere}]", false},
		// A reader is checked against its whole checkout, others against
		// their own workdir.
		{"branches: [{agent: reader}, {agent: plain, workdir: web}]", true},
		{"branches: [{agent: reader, workdir: api}, {agent: plain, workdir: web}]", true},
		{"branches: [{agent: reader, workdir: api}, {agent: plain, workdir: own/web}]", true},
		{"branches: [{agent: reader, workdir: own/api}, {agent: plain, workdir: api}]", false},
		{"branches: [{agent: editor, workdir: api}, {agent: plain, workdir: web}]", false},
		{"branches: [{agent: editor, workdir: api}, {agent: plain}]", true},
		{"branches: [{agent: editor, workdir: api}, {agent: plain, workdir: api/v1}]", true},
		{"branches: [{agent: reader}, {agent: plain, workdir: link}]", true},
		{"branches: [{agent: reader, workdir: '{{ .Event.d }}'}, {agent: plain, workdir: ' {{ .Event.d }}'}]", true},
		{"workdir: 'w{{ .Branch.Index }}', branches: [{agent: reader}, {agent: plain}]", false},
		{"worktree: true, branches: [{agent: reader}, {agent: plain}]", false},
	} {
		_, err := project(t, limited, map[string]string{"f": "steps:\n  s: {parallel: {prompt: hi, " + c.branches + "}}\n"}, checkouts)
		if (err != nil) != c.refused || (err != nil && !strings.Contains(err.Error(), "set worktree: true")) {
			t.Errorf("%s: %v", c.branches, err)
		}
	}
}

// checkouts makes dir a checkout, with another one in own and a link to web.
func checkouts(t *testing.T, dir string) {
	for _, d := range []string{".git", "own/.git", "web"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("web", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
}

func TestSharedWorkdirWarnings(t *testing.T) {
	const cron = "trigger: {type: cron, schedule: '* * * * *'}\n"
	one := func(agent string) string { return cron + "steps:\n  s: {agent: " + agent + ", prompt: hi}\n" }
	tree := func(agent string) string {
		return cron + "steps:\n  s: {parallel: {prompt: hi, count: 1, agent: " + agent + ", worktree: true}}\n"
	}
	for _, c := range []struct {
		name string
		a, b string
		want int
	}{
		{"reader and writer", one("reader"), one("plain"), 1},
		{"two readers", one("reader"), one("reader"), 0},
		{"writer in a worktree", one("reader"), tree("plain"), 0},
		{"reader in a worktree", tree("reader"), one("plain"), 0},
		{"editor in a worktree", tree("editor"), one("plain"), 1},
		{"manual", one("reader"), "steps:\n  s: {agent: plain, prompt: hi}\n", 0},
		{"other directory", one("reader"), one("elsewhere"), 0},
		{"writer below", one("reader"), one("plain, workdir: web"), 1},
		{"writer beside", one("reader, workdir: api"), one("plain, workdir: web"), 1},
		{"writer in another checkout", one("reader, workdir: own"), one("plain, workdir: web"), 0},
		{"editor in a worktree, writer below", tree("editor"), one("plain, workdir: web"), 1},
	} {
		p, err := project(t, limited, map[string]string{"a": c.a, "b": c.b}, checkouts)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.SharedWorkdirWarnings(); len(got) != c.want {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}

func TestControlFiles(t *testing.T) {
	p, err := project(t, limited, map[string]string{"f": "steps:\n  s: {agent: dry, prompt_file: /mola.yaml}\n  o: {agent: dry, prompt_file: ./flows/../flows/f.yaml}\n  p: {parallel: {agent: dry, prompt_file: flows/f.yaml, count: 1}}\n"})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.ControlFiles(); !slices.Equal(got, []string{"flows", "flows/f.yaml", "mola.yaml"}) {
		t.Fatal(got)
	}
}

// One line covers the calls that the same others can spoil.
func TestSharedWorkdirWarningsAreGrouped(t *testing.T) {
	const cron = "trigger: {type: cron, schedule: '* * * * *'}\n"
	p, err := project(t, limited+"  other: {harness: claude-code, access: none}\n", map[string]string{
		"build": cron + "steps:\n  s: {agent: plain, prompt: x}\n",
		"look":  cron + "steps:\n  a: {agent: reader, prompt: x, next: b}\n  b: {parallel: {prompt: x, branches: [{agent: reader}, {agent: other}]}}\n",
		"plan":  cron + "steps:\n  a: {agent: reader, prompt: x, next: b}\n  b: {agent: plain, prompt: x}\n",
	}, checkouts)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"look/a (reader) or look/b (reader, other) may run while build/s (plain) or plan/b (plain) changes the same checkout, which would count as a change by reader, other; run plain in worktrees",
		"plan/a (reader) may run while build/s (plain) changes the same checkout, which would count as a change by reader; run plain in worktrees",
	}
	if got := p.SharedWorkdirWarnings(); !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}
