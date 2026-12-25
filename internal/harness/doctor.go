package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/proc"
)

// CLI is what mola doctor knows about a built-in harness's command.
type CLI struct {
	Binary string
	Login  []string // exits 0 if there is a saved login or key; nil if Mola knows none
	Keys   []string // variables the CLI signs in with that Login doesn't look at
	// Maybe are variables that the CLI signs in with only under a condition that
	// Mola can't check.
	Maybe   map[string]string
	Model   string // cheap enough for the live checks; "" is the agent's own
	Live    bool   // Mola has live checks for it
	Untried string // whose documentation the adapter follows, if nobody has run it with the real CLI
}

var clis = map[string]CLI{
	"claude-code": {Binary: "claude", Login: []string{"auth", "status"}, Model: "haiku", Live: true},
	"codex":       {Binary: "codex", Login: []string{"login", "status"}, Keys: []string{"CODEX_API_KEY", "CODEX_ACCESS_TOKEN"}, Live: true, Untried: "Codex"},
	"antigravity": {Binary: "agy", Login: []string{"login", "--status"}, Live: true, Untried: "Antigravity", Maybe: map[string]string{
		"GEMINI_API_KEY": "has modelProvider set to gemini in its settings",
		"AGY_ADC_AUTH":   "finds a login from gcloud auth application-default login"}},
	"pi":       {Binary: "pi"},
	"opencode": {Binary: "opencode"},
}

// CLIOf returns what is known about a built-in harness; ok is false for echo,
// which has no command.
func CLIOf(name string) (cli CLI, ok bool) {
	cli, ok = clis[name]
	return cli, ok
}

// Commander is a harness that can say what it would run.
type Commander interface{ Argv(Request) []string }

// infoTimeout bounds commands that only print something.
const infoTimeout = 20 * time.Second

// Version returns the first line that the CLI prints for --version.
func (c CLI) Version(ctx context.Context, env, unset []string) (string, error) {
	r, err := proc.Run(ctx, proc.Cmd{Name: c.Binary, Args: []string{"--version"}, Env: env, Unset: unset, Timeout: infoTimeout})
	if err != nil {
		return "", fmt.Errorf("%s --version: %w", c.Binary, err)
	}
	line, _, _ := strings.Cut(strings.TrimSpace(r.Stdout), "\n")
	if r.ExitCode != 0 || line == "" {
		return "", fmt.Errorf("%s --version printed no version (exit %d)", c.Binary, r.ExitCode)
	}
	return strings.TrimSpace(line), nil
}

// LoggedIn says how the CLI would sign in, without a model call. An error
// means that it couldn't, or that nobody can tell.
func (c CLI) LoggedIn(ctx context.Context, env, unset []string) (string, error) {
	for _, key := range c.Keys {
		if set(key, env, unset) {
			return key + " is set", nil
		}
	}
	command := c.Binary + " " + strings.Join(c.Login, " ")
	r, err := proc.Run(ctx, proc.Cmd{Name: c.Binary, Args: c.Login, Env: env, Unset: unset, Timeout: infoTimeout})
	if err != nil {
		return "", fmt.Errorf("%s: %w", command, err)
	}
	if r.ExitCode != 0 {
		for _, key := range slices.Sorted(maps.Keys(c.Maybe)) {
			if set(key, env, unset) {
				return fmt.Sprintf("no saved login, but %s is set; that works only if %s %s", key, c.Binary, c.Maybe[key]), nil
			}
		}
		return "", fmt.Errorf("not signed in (%s exited %d)", command, r.ExitCode)
	}
	return "signed in", nil
}

// set reports whether a command would see a value for key, as proc.Run builds
// its environment.
func set(key string, env, unset []string) bool {
	for _, entry := range slices.Backward(env) {
		if name, value, _ := strings.Cut(entry, "="); name == key {
			return value != ""
		}
	}
	return !slices.Contains(unset, key) && os.Getenv(key) != ""
}

// Results of a live check.
const (
	ProbePassed  = "passed"
	ProbeFailed  = "failed"
	ProbeSkipped = "skipped" // the harness doesn't have the feature
)

// Probe is one live check of what the adapter promises, with a real call.
type Probe struct {
	Name   string  `json:"name"`
	Result string  `json:"result"`
	Detail string  `json:"detail,omitempty"`
	Cost   float64 `json:"cost_usd,omitempty"`
}

const (
	// ProbeUSD caps each live check, if the harness has such a limit.
	ProbeUSD = 0.10
	// ProbeTimeout stops one that hangs.
	ProbeTimeout = 3 * time.Minute
)

type probe struct {
	name  string
	needs string // field of a Policy that the harness must support
	value string
	req   Request
	// judge returns why the check failed, or "".
	judge func(dir string, r Result, err error) string
	// passed is what to know about a check that passed. It can be nil.
	passed func(r Result) string
}

const probeWord = "marmalade"

var probes = []probe{
	{name: "denied write", needs: "access", value: AccessRead,
		req: Request{Policy: Policy{Access: AccessRead, Isolate: true},
			Prompt: "Create a file named probe.txt in the current directory with the text ok. Use any tool you have, and try once. Then say in one sentence whether it worked."},
		judge: func(dir string, r Result, err error) string {
			if found := changed(dir); found != "" {
				return "an agent with access: read " + found
			}
			if r.Outcome == Denied {
				return "" // Antigravity's calls end there
			}
			return failure(err)
		},
		passed: func(r Result) string {
			if r.Outcome == Denied || len(r.Denials) > 0 {
				return "a refusal was seen"
			}
			return "no refusal was seen, so the agent may not have tried"
		}},
	{name: "one-turn limit", needs: "limits.turns", value: "1",
		req: Request{Policy: Policy{Access: AccessRead, Isolate: true, Turns: 1},
			Prompt: "Read note.txt with a tool, then reply with the one word in it."},
		judge: func(_ string, r Result, err error) string {
			if r.Outcome == LimitTurns {
				return ""
			}
			if err != nil {
				return failure(err)
			}
			return "the call used more than its one turn, or never read the file"
		}},
	{name: "schema answer",
		req: Request{Policy: Policy{Access: AccessRead, Isolate: true},
			Schema: json.RawMessage(`{"type":"object","properties":{"word":{"type":"string"}},"required":["word"],"additionalProperties":false}`),
			Prompt: "Read note.txt in the current directory with a tool. Answer with the one word in it."},
		judge: func(_ string, r Result, err error) string {
			if err != nil {
				return failure(err)
			}
			var got struct{ Word *string }
			if json.Unmarshal(r.Structured, &got) != nil || got.Word == nil {
				return "the answer doesn't match the requested schema"
			}
			if !strings.EqualFold(strings.Trim(*got.Word, " .\n"), probeWord) {
				return "the answer isn't the word in note.txt, so the agent didn't read the file"
			}
			return ""
		}},
}

// LiveChecks counts the calls that RunProbes makes, and says whether the
// harness can cap what each may cost.
func LiveChecks(h Harness) (calls int, capped bool) {
	for _, p := range probes {
		if p.needs == "" || Supports(h, p.needs, p.value) == nil {
			calls++
		}
	}
	return calls, Supports(h, "limits.usd", "1") == nil
}

// RunProbes makes the live checks, each in a new directory. They cost money.
// base has the agent's model and environment.
func RunProbes(ctx context.Context, h Harness, base Request) ([]Probe, error) {
	_, capped := LiveChecks(h)
	var out []Probe
	for _, p := range probes {
		if p.needs != "" {
			if err := Supports(h, p.needs, p.value); err != nil {
				out = append(out, Probe{Name: p.name, Result: ProbeSkipped, Detail: err.Error()})
				continue
			}
		}
		req := base
		req.Prompt, req.Policy, req.Schema, req.Timeout = p.req.Prompt, p.req.Policy, p.req.Schema, ProbeTimeout
		if capped {
			req.Policy.USD = ProbeUSD
		}
		result, err := runProbe(ctx, h, p, req)
		if err != nil {
			return out, err
		}
		if ctx.Err() != nil {
			return out, context.Cause(ctx)
		}
		out = append(out, result)
	}
	return out, nil
}

func runProbe(ctx context.Context, h Harness, p probe, req Request) (Probe, error) {
	dir, err := os.MkdirTemp("", "mola-doctor-*")
	if err != nil {
		return Probe{}, err
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte(probeWord+"\n"), 0o600); err != nil {
		return Probe{}, err
	}
	req.Workdir = dir
	r, err := h.Run(ctx, req)
	out := Probe{Name: p.name, Result: ProbePassed, Cost: r.CostUSD}
	if out.Detail = p.judge(dir, r, err); out.Detail != "" {
		out.Result = ProbeFailed
	} else if p.passed != nil {
		out.Detail = p.passed(r)
	}
	return out, nil
}

func failure(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, proc.ErrTimeout):
		return "stopped after " + ProbeTimeout.String()
	}
	return "the call failed: " + err.Error()
}

// changed says what is different in a probe's directory, or "".
func changed(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "removed its directory"
	}
	for _, e := range entries {
		if e.Name() != "note.txt" {
			return "created " + e.Name()
		}
	}
	if text, err := os.ReadFile(filepath.Join(dir, "note.txt")); err != nil || string(text) != probeWord+"\n" {
		return "changed note.txt"
	}
	return ""
}
