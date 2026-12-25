package harness

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// What an agent may do to the workspace. An empty access level leaves it to
// the CLI and the agent's own arguments.
const (
	AccessNone = "none"
	AccessRead = "read"
	AccessEdit = "edit"
	AccessFull = "full"
)

// Policy is the part of an agent's limits that its CLI has to enforce.
type Policy struct {
	Access   string
	Commands []string // shell command patterns, with AccessEdit
	Turns    int      // 0 is no limit
	USD      float64  // 0 is no limit
	Isolate  bool     // ignore the user's and the repository's CLI settings
	Effort   string
}

// Limiter is a harness that can pass a Policy to its CLI. Mola refuses limits
// on any other harness.
type Limiter interface {
	// Supports returns an error if the CLI can't express a value of a field.
	// The fields are named as in mola.yaml: access, commands, limits.turns,
	// limits.usd, isolate and effort.
	Supports(field, value string) error
	// Flags returns the arguments that Mola adds before the agent's own.
	Flags(Policy) []string
	// Conflict returns an error if the agent's own arguments or environment
	// would change what p asks for.
	Conflict(p Policy, args []string, env map[string]string) error
	// Gaps says in plain words what p does not stop, also because of the
	// agent's own arguments.
	Gaps(p Policy, args []string) []string
}

// ModelChecker is a harness that can't take every model name. An error says
// what it takes.
type ModelChecker interface{ CheckModel(model string) error }

// DirChecker is a harness that refuses to start in some directories. Its Run
// makes the same check.
type DirChecker interface {
	CheckDirs(context.Context, Request) error
}

// Supports reports whether h can enforce one field of a policy.
func Supports(h Harness, field, value string) error {
	if l, ok := h.(Limiter); ok {
		return l.Supports(field, value)
	}
	return fmt.Errorf("Mola has no way to pass it to this CLI")
}

// The echo harness calls nothing, so it can promise anything.
func (Echo) Supports(string, string) error                      { return nil }
func (Echo) Flags(Policy) []string                              { return nil }
func (Echo) Conflict(Policy, []string, map[string]string) error { return nil }
func (Echo) Gaps(Policy, []string) []string                     { return nil }

var claudeEfforts = []string{"low", "medium", "high", "xhigh", "max"}

func (ClaudeCode) Supports(field, value string) error {
	// The CLI only warns about an unknown level, and then uses its default.
	if field == "effort" && !slices.Contains(claudeEfforts, value) {
		return fmt.Errorf("Claude Code takes %s", strings.Join(claudeEfforts, ", "))
	}
	return nil
}

func (ClaudeCode) Flags(p Policy) []string {
	var args []string
	switch p.Access {
	case AccessNone:
		// --tools covers only the built-in tools.
		args = append(args, "--tools", "", "--disallowedTools", "mcp__*")
	case AccessRead:
		args = append(args, "--tools", "Read,Grep,Glob", "--disallowedTools", "mcp__*", "--permission-mode", "dontAsk")
		if p.Isolate {
			args = append(args, "--restricted") // also keeps reads inside the working directories
		}
	case AccessEdit:
		args = append(args, "--permission-mode", "acceptEdits")
		if len(p.Commands) > 0 {
			args = append(args, "--allowedTools")
			for _, c := range p.Commands {
				args = append(args, "Bash("+c+")")
			}
		}
	}
	if p.Isolate {
		args = append(args, "--setting-sources", "", "--strict-mcp-config")
	}
	if p.Turns > 0 {
		args = append(args, "--max-turns", strconv.Itoa(p.Turns))
	}
	if p.USD > 0 {
		args = append(args, "--max-budget-usd", strconv.FormatFloat(p.USD, 'f', -1, 64))
	}
	if p.Effort != "" {
		args = append(args, "--effort", p.Effort)
	}
	return args
}

// claudeEffortEnv beats --effort.
const claudeEffortEnv = "CLAUDE_CODE_EFFORT_LEVEL"

func (ClaudeCode) Conflict(p Policy, args []string, env map[string]string) error {
	field := map[string]string{}
	add := func(name string, flags ...string) {
		for _, f := range flags {
			field[f] = name
		}
	}
	if p.Access != "" && p.Access != AccessFull {
		add("access", "--permission-mode", "--dangerously-skip-permissions", "--allow-dangerously-skip-permissions", "--permission-prompt-tool", "--allowedTools", "--allowed-tools")
	}
	switch p.Access {
	case AccessNone, AccessRead:
		add("access", "--tools", "--disallowedTools", "--disallowed-tools")
	case AccessEdit:
		add("commands", "--allowedTools", "--allowed-tools")
		add("repos", "--add-dir")
	}
	if p.Isolate {
		add("isolate", "--setting-sources")
	}
	if p.Turns > 0 {
		add("limits.turns", "--max-turns")
	}
	if p.USD > 0 {
		add("limits.usd", "--max-budget-usd")
	}
	if p.Effort != "" {
		add("effort", "--effort")
		if _, ok := env[claudeEffortEnv]; ok {
			return fmt.Errorf("%s in env overrides effort; remove one of them", claudeEffortEnv)
		}
	}
	for _, arg := range args {
		flag, _, _ := strings.Cut(arg, "=")
		if name := field[flag]; name != "" {
			return fmt.Errorf("%s in args contradicts the agent's limits; remove it and use %s", flag, name)
		}
	}
	return nil
}

// claudeOpenFlags load settings, tools or agents from files or JSON that Mola
// doesn't read. Their rules are added to the ones Mola passes.
var claudeOpenFlags = []string{"--settings", "--mcp-config", "--plugin-dir", "--agents"}

func (ClaudeCode) Gaps(p Policy, args []string) []string {
	var out []string
	if p.Access != "" && p.Access != AccessFull {
		var open []string
		for _, arg := range args {
			if flag, _, _ := strings.Cut(arg, "="); slices.Contains(claudeOpenFlags, flag) && !slices.Contains(open, flag) {
				open = append(open, flag)
			}
		}
		if len(open) > 0 {
			out = append(out, strings.Join(open, ", ")+" in args can allow more than access and commands do, or run hooks")
		}
	}
	if p.Access != "" && !p.Isolate {
		out = append(out, "your Claude settings and the repository's load: their hooks run commands, and their allow rules apply")
	}
	switch p.Access {
	case AccessEdit:
		out = append(out, "commands are matched as text, so an allowed command can start any other program")
	case AccessFull:
		out = append(out, "Mola passes no permission flags, so args decide what the agent may do")
	}
	if p.USD > 0 {
		out = append(out, "Claude checks its cost after each reply, so a call can end above limits.usd")
	}
	return out
}
