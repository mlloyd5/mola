package harness

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestClaudeFlags(t *testing.T) {
	for _, c := range []struct {
		name string
		p    Policy
		want []string
	}{
		{"nothing set", Policy{}, nil},
		{"none", Policy{Access: "none", Isolate: true}, []string{"--tools", "", "--disallowedTools", "mcp__*", "--setting-sources", "", "--strict-mcp-config"}},
		{"read", Policy{Access: "read", Isolate: true}, []string{"--tools", "Read,Grep,Glob", "--disallowedTools", "mcp__*", "--permission-mode", "dontAsk",
			"--restricted", "--setting-sources", "", "--strict-mcp-config"}},
		// --restricted would ignore the settings that isolate: false asks for.
		{"read with settings", Policy{Access: "read"}, []string{"--tools", "Read,Grep,Glob", "--disallowedTools", "mcp__*", "--permission-mode", "dontAsk"}},
		{"edit", Policy{Access: "edit"}, []string{"--permission-mode", "acceptEdits"}},
		{"edit with commands", Policy{Access: "edit", Commands: []string{"go test *", "ls"}},
			[]string{"--permission-mode", "acceptEdits", "--allowedTools", "Bash(go test *)", "Bash(ls)"}},
		{"full", Policy{Access: "full"}, nil},
		{"limits", Policy{Turns: 30, USD: 0.25, Effort: "high"}, []string{"--max-turns", "30", "--max-budget-usd", "0.25", "--effort", "high"}},
	} {
		if got := (ClaudeCode{}).Flags(c.p); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}

func TestClaudeConflicts(t *testing.T) {
	read, edit, full := Policy{Access: "read", Isolate: true}, Policy{Access: "edit"}, Policy{Access: "full", Turns: 3}
	for _, c := range []struct {
		p    Policy
		args string
		want string // "" is fine
	}{
		{Policy{}, "--permission-mode plan --tools Bash --max-turns 3", ""},
		{read, "--verbose --append-system-prompt hi", ""},
		{read, "--permission-mode plan", "use access"},
		{read, "--permission-mode=plan", "--permission-mode in args"},
		{read, "--tools Bash", "use access"},
		{read, "--dangerously-skip-permissions", "use access"},
		{read, "--setting-sources user", "use isolate"},
		{edit, "--setting-sources user --disallowedTools WebFetch", ""},
		{edit, "--allowedTools Bash", "use commands"},
		{edit, "--add-dir /x", "use repos"},
		{full, "--permission-mode bypassPermissions --add-dir /x", ""},
		{full, "--max-turns 9", "use limits.turns"},
		{Policy{USD: 1}, "--max-budget-usd 9", "use limits.usd"},
		{Policy{Effort: "low"}, "--effort max", "use effort"},
	} {
		err := (ClaudeCode{}).Conflict(c.p, strings.Fields(c.args), nil)
		if (err == nil) != (c.want == "") || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%+v %s: %v", c.p, c.args, err)
		}
	}
	env := map[string]string{"CLAUDE_CODE_EFFORT_LEVEL": "max"}
	if err := (ClaudeCode{}).Conflict(Policy{Effort: "low"}, nil, env); err == nil {
		t.Error("env overrides effort")
	}
	if err := (ClaudeCode{}).Conflict(Policy{}, nil, env); err != nil {
		t.Error(err)
	}
}

func TestOnlySomeHarnessesTakeLimits(t *testing.T) {
	for _, h := range []Harness{Pi{}, OpenCode{}, Command{}} {
		if Supports(h, "access", "read") == nil {
			t.Errorf("%T claims to enforce access", h)
		}
	}
	for _, c := range []struct {
		h            Harness
		field, value string
		ok           bool
	}{{ClaudeCode{}, "access", "read", true}, {ClaudeCode{}, "effort", "max", true}, {ClaudeCode{}, "effort", "hgih", false}, {Echo{}, "effort", "x", true},
		{Codex{}, "access", "read", true}, {Codex{}, "access", "edit", true}, {Codex{}, "access", "none", false}, {Codex{}, "commands", "ls", false},
		{Codex{}, "limits.turns", "3", false}, {Codex{}, "limits.usd", "3", false}, {Codex{}, "isolate", "true", true}, {Codex{}, "effort", "ultra", true}, {Codex{}, "effort", "hgih", false}} {
		if err := Supports(c.h, c.field, c.value); (err == nil) != c.ok {
			t.Errorf("%T %s %s: %v", c.h, c.field, c.value, err)
		}
	}
}

func TestClaudeCommandLine(t *testing.T) {
	fakeClaude(t, `{"subtype":"success","result":"ok","structured_output":{}}`, `for a in "$@"; do printf '<%s>' "$a"; done >args; echo "${CLAUDE_CODE_EFFORT_LEVEL-unset} ${OPENAI_API_KEY-unset}" >env`)
	t.Setenv("CLAUDE_CODE_EFFORT_LEVEL", "low")
	t.Setenv("OPENAI_API_KEY", "k")
	dir := t.TempDir()
	call := func(req Request) (args, env string) {
		t.Helper()
		req.Workdir = dir
		if _, err := (ClaudeCode{}).Run(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		a, _ := os.ReadFile(filepath.Join(dir, "args"))
		e, _ := os.ReadFile(filepath.Join(dir, "env"))
		return string(a), strings.TrimSpace(string(e))
	}
	// Without limits the command and environment are what they always were.
	if args, env := call(Request{Model: "m", Args: []string{"--x"}}); args != "<-p><--output-format><json><--model><m><--x>" || env != "low k" {
		t.Fatal(args, env)
	}
	args, env := call(Request{Policy: Policy{Turns: 2, Effort: "high"}, Schema: []byte(`{"type":"object"}`), Dirs: []string{"/lib"}, Args: []string{"--x"}, Unset: []string{"OPENAI_API_KEY"}})
	if args != `<-p><--output-format><json><--max-turns><2><--effort><high><--json-schema><{"type":"object"}><--add-dir></lib><--x>` || env != "unset unset" {
		t.Fatal(args, env)
	}
}

func TestOtherKeys(t *testing.T) {
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "OPENAI_API_KEY", "GEMINI_API_KEY", "AWS_BEARER_TOKEN_BEDROCK", "GITHUB_TOKEN"} {
		t.Setenv(name, "x")
	}
	claude := OtherKeys("claude-code", []string{"GEMINI_API_KEY"})
	for name, removed := range map[string]bool{"ANTHROPIC_API_KEY": false, "OPENAI_API_KEY": true, "GEMINI_API_KEY": false, "AWS_BEARER_TOKEN_BEDROCK": false, "GITHUB_TOKEN": false} {
		if slices.Contains(claude, name) != removed {
			t.Errorf("claude-code: %s in %v", name, claude)
		}
	}
	codex := OtherKeys("codex", nil)
	if !slices.Contains(codex, "ANTHROPIC_AUTH_TOKEN") || !slices.Contains(codex, "GEMINI_API_KEY") || slices.Contains(codex, "OPENAI_API_KEY") {
		t.Error(codex)
	}
}
