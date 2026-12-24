// Package harness adapts agent CLIs (Claude Code, Codex, anything that reads
// a prompt on stdin) to one interface.
package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"text/template"
	"time"

	"github.com/mlloyd5/mola/internal/proc"
)

// Request is one prompt invocation.
type Request struct {
	Prompt  string
	Model   string
	Args    []string
	Workdir string
	// Dirs are extra directories outside Workdir the agent may use. Claude
	// Code receives them as --add-dir; custom commands can use {{.Dirs}}.
	Dirs []string
	// WriteDirs are the Dirs the agent may change. Codex makes every
	// --add-dir directory writable, so it only receives these.
	WriteDirs []string
	Env       []string
	Timeout   time.Duration
	// Redact, if set, cleans CLI output quoted in errors. It runs before the
	// text is shortened, so a cut can't leave part of a secret behind.
	Redact func(string) string
}

// Result is what the agent produced.
type Result struct {
	CostKnown                 bool
	InputTokens, OutputTokens int64
	Text                      string
	CostUSD                   float64
	SessionID                 string
}

type Harness interface {
	Run(ctx context.Context, req Request) (Result, error)
}

// The built-in adapters are stateless; custom commands may shadow them.
var builtins = map[string]Harness{
	"claude-code": ClaudeCode{},
	"codex":       Codex{},
	"echo":        Echo{},
	"pi":          Pi{},
	"opencode":    OpenCode{},
}

func IsBuiltin(name string) bool { return builtins[name] != nil }

// New returns the harness with the given name. custom maps names to command
// templates for user-defined harnesses.
func New(name string, custom map[string][]string) (Harness, error) {
	if cmd, ok := custom[name]; ok {
		return Command{Argv: cmd}, nil
	}
	if h := builtins[name]; h != nil {
		return h, nil
	}
	return nil, fmt.Errorf("unknown harness %q", name)
}

func (req Request) errWithOutput(what string, r proc.Result) error {
	msg := strings.TrimSpace(r.Stderr)
	if msg == "" {
		msg = strings.TrimSpace(r.Stdout)
	}
	if req.Redact != nil {
		msg = req.Redact(msg)
	}
	if len(msg) > 2000 {
		msg = msg[len(msg)-2000:]
	}
	return fmt.Errorf("%s exited %d: %s", what, r.ExitCode, msg)
}

// ClaudeCode runs `claude -p --output-format json` with the prompt on stdin.
type ClaudeCode struct{}

func (ClaudeCode) Run(ctx context.Context, req Request) (Result, error) {
	args := []string{"-p", "--output-format", "json"}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	args = append(args, addDirs(req.Dirs)...)
	args = append(args, req.Args...)
	r, err := proc.Run(ctx, proc.Cmd{Name: "claude", Args: args, Dir: req.Workdir, Env: req.Env,
		Stdin: strings.NewReader(req.Prompt), Timeout: req.Timeout})
	if err != nil {
		return Result{}, fmt.Errorf("claude: %w", err)
	}
	var out struct {
		Result    string   `json:"result"`
		IsError   bool     `json:"is_error"`
		CostUSD   *float64 `json:"total_cost_usd"`
		SessionID string   `json:"session_id"`
	}
	if jerr := json.Unmarshal([]byte(r.Stdout), &out); jerr != nil {
		if r.ExitCode != 0 {
			return Result{}, req.errWithOutput("claude", r)
		}
		return Result{}, fmt.Errorf("claude: parse json output: %w", jerr)
	}
	res := Result{Text: out.Result, SessionID: out.SessionID}
	if out.CostUSD != nil && *out.CostUSD >= 0 {
		res.CostUSD, res.CostKnown = *out.CostUSD, true
	}
	if out.IsError || r.ExitCode != 0 {
		return res, fmt.Errorf("claude reported an error: %s", strings.TrimSpace(out.Result))
	}
	return res, nil
}

// Codex runs `codex exec` and reads the final message from a temp file.
type Codex struct{}

func (Codex) Run(ctx context.Context, req Request) (Result, error) {
	f, err := os.CreateTemp("", "mola-codex-*.txt")
	if err != nil {
		return Result{}, err
	}
	f.Close()
	defer os.Remove(f.Name())
	args := []string{"exec", "--output-last-message", f.Name()}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	args = append(args, addDirs(req.WriteDirs)...)
	args = append(args, req.Args...)
	// Codex controls analytics separately from custom OTLP exporters.
	args = append(args, "-c", "analytics.enabled=false", "-c", "feedback.enabled=false",
		"-c", "otel.exporter=\"none\"", "-c", "otel.trace_exporter=\"none\"",
		"-c", "otel.metrics_exporter=\"none\"", "-c", "check_for_update_on_startup=false",
		"-") // prompt from stdin
	r, err := proc.Run(ctx, proc.Cmd{Name: "codex", Args: args, Dir: req.Workdir, Env: req.Env,
		Stdin: strings.NewReader(req.Prompt), Timeout: req.Timeout})
	if err != nil {
		return Result{}, fmt.Errorf("codex: %w", err)
	}
	if r.ExitCode != 0 {
		return Result{}, req.errWithOutput("codex", r)
	}
	b, err := os.ReadFile(f.Name())
	if err != nil {
		return Result{}, err
	}
	return Result{Text: string(b)}, nil
}

func addDirs(dirs []string) []string {
	var args []string
	for _, d := range dirs {
		args = append(args, "--add-dir", d)
	}
	return args
}

// Command is a user-defined harness: argv templates (may use {{.Model}} and
// {{.Dirs}}), prompt on stdin, stdout is the result.
type Command struct{ Argv []string }

func (c Command) Run(ctx context.Context, req Request) (Result, error) {
	argv := make([]string, 0, len(c.Argv)+len(req.Args))
	for _, a := range c.Argv {
		args, err := req.expand(a)
		if err != nil {
			return Result{}, err
		}
		argv = append(argv, args...)
	}
	argv = append(argv, req.Args...)
	if len(argv) == 0 {
		return Result{}, fmt.Errorf("harness command is empty")
	}
	r, err := proc.Run(ctx, proc.Cmd{Name: argv[0], Args: argv[1:], Dir: req.Workdir, Env: req.Env,
		Stdin: strings.NewReader(req.Prompt), Timeout: req.Timeout})
	if err != nil {
		return Result{}, fmt.Errorf("%s: %w", argv[0], err)
	}
	if r.ExitCode != 0 {
		return Result{}, req.errWithOutput(argv[0], r)
	}
	return Result{Text: r.Stdout}, nil
}

var dirsRef = regexp.MustCompile(`\{\{\s*\.(Dirs|WriteDirs)\s*\}\}`)

// expand renders one command element. An element that uses {{.Dirs}} or
// {{.WriteDirs}} becomes one argument per directory, or none: a list can't be
// passed as a single argument.
func (req Request) expand(arg string) ([]string, error) {
	ref := dirsRef.FindStringSubmatch(arg)
	if ref == nil {
		out, err := renderArg(arg, req)
		return []string{out}, err
	}
	dirs := req.Dirs
	if ref[1] == "WriteDirs" {
		dirs = req.WriteDirs
	}
	var args []string
	for _, dir := range dirs {
		out, err := renderArg(strings.ReplaceAll(arg, ref[0], "{{.Dir}}"), struct {
			Request
			Dir string
		}{req, dir})
		if err != nil {
			return nil, err
		}
		args = append(args, out)
	}
	return args, nil
}

func renderArg(arg string, data any) (string, error) {
	t, err := template.New("arg").Parse(arg)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	err = t.Execute(&b, data)
	return b.String(), err
}

// Echo returns the rendered prompt. Useful for dry runs and tests.
type Echo struct{}

func (Echo) Run(_ context.Context, req Request) (Result, error) {
	return Result{Text: req.Prompt, CostKnown: true}, nil
}
