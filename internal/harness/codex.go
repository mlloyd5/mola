package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Codex runs `codex exec --json` with the prompt on stdin. The answer comes
// from a file, and the events only say how the turn ended and what it used.
//
// It follows the documentation and source of Codex 0.180. Nobody has run it
// with the real CLI yet: mola doctor -live does that.
type Codex struct{}

// codexSwitches are flags that Codex accepts only once. Mola leaves out the
// ones an agent already has in its args.
var codexSwitches = []string{"--json", "--skip-git-repo-check", "--ephemeral", "--ignore-user-config", "--ignore-rules"}

func (Codex) Run(ctx context.Context, req Request) (Result, error) {
	dir, err := os.MkdirTemp("", "mola-codex-*")
	if err != nil {
		return Result{}, err
	}
	defer os.RemoveAll(dir)
	answer, schema := filepath.Join(dir, "answer.txt"), filepath.Join(dir, "schema.json")
	if err := os.WriteFile(schema, req.Schema, 0o600); err != nil {
		return Result{}, err
	}
	var events codexEvents
	r, parseErr, err := streamJSON(ctx, req, "codex", codexArgs(req, answer, schema), events.read)
	res := events.result(req)
	if err != nil {
		return res, fmt.Errorf("codex: %w", err)
	}
	text, err := os.ReadFile(answer)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return res, err
	}
	res.Text = string(text)
	res.Outcome, res.Detail = events.outcome(r.ExitCode, strings.TrimSpace(r.Stderr), parseErr)
	if res.Outcome == OK {
		res.Outcome, res.Detail = codexAnswer(&res, len(req.Schema) > 0)
	}
	res.Detail = req.quote(res.Detail)
	if res.Outcome == OK {
		return res, nil
	}
	return res, codexError(res)
}

// Argv is the command that Run starts, with names in place of its temp files.
func (Codex) Argv(req Request) []string {
	return append([]string{"codex"}, codexArgs(req, "ANSWER_FILE", "SCHEMA_FILE")...)
}

func codexArgs(req Request, answer, schema string) []string {
	args := []string{"exec", "--output-last-message", answer, "--json"}
	if len(req.Schema) > 0 {
		args = append(args, "--output-schema", schema)
	}
	if !inRepository(req.Workdir) {
		args = append(args, "--skip-git-repo-check") // Codex refuses to start there otherwise
	}
	args = append(args, Codex{}.Flags(req.Policy)...)
	own := codexOptions(req.Args)
	args = slices.DeleteFunc(args, func(arg string) bool {
		return slices.Contains(codexSwitches, arg) && slices.ContainsFunc(own, func(o codexOption) bool { return o.name == arg })
	})
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	args = append(args, addDirs(req.WriteDirs)...)
	args = append(args, req.Args...)
	// Codex controls analytics separately from custom OTLP exporters.
	return append(args, "-c", "analytics.enabled=false", "-c", "feedback.enabled=false",
		"-c", "otel.exporter=\"none\"", "-c", "otel.trace_exporter=\"none\"",
		"-c", "otel.metrics_exporter=\"none\"", "-c", "check_for_update_on_startup=false",
		"-") // prompt from stdin
}

// inRepository looks for .git the way Codex does, from the real path upwards.
func inRepository(dir string) bool {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	for ; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
		if dir == filepath.Dir(dir) {
			return false
		}
	}
}

// codexEvents is what Mola keeps of a run's events. Codex starts another turn
// by itself when it follows a goal, so there can be several.
type codexEvents struct {
	thread    string
	running   bool   // a turn has started and not ended
	completed bool   // the last turn that ended was completed
	failure   string // why the last turn that ended failed
	lastError string // since the last completed turn; may have been retried, so it only explains a failure
	warning   string // the same for a message that Codex sends as an item
	usage     codexUsage
	unknown   bool // a turn didn't say what it used, or the events weren't read to the end
	declined  []string
}

type codexUsage struct {
	// Input includes the tokens read from the cache and those written to it.
	Input      int64 `json:"input_tokens"`
	CacheRead  int64 `json:"cached_input_tokens"`
	CacheWrite int64 `json:"cache_write_input_tokens"`
	Output     int64 `json:"output_tokens"` // includes reasoning
}

type codexEvent struct {
	Type     string
	ThreadID optional[string] `json:"thread_id"`
	Usage    optional[*codexUsage]
	Message  optional[string]
	Error    optional[struct{ Message string }]
	Item     optional[struct{ Type, Status, Command, Message string }]
}

func (c *codexEvents) read(dec *json.Decoder) error {
	for {
		var ev codexEvent
		if err := dec.Decode(&ev); err == io.EOF {
			return nil
		} else if err != nil {
			c.unknown = true // what comes after it isn't read
			return err
		}
		c.add(ev)
	}
}

func (c *codexEvents) add(ev codexEvent) {
	switch ev.Type {
	case "thread.started":
		c.thread = ev.ThreadID.v
	case "turn.started":
		c.running = true
	case "turn.completed":
		c.running, c.completed, c.failure = false, true, ""
		c.lastError, c.warning = "", "" // whatever it was, the turn got past it
		if u := ev.Usage.v; u != nil {
			c.usage.Input += u.Input
			c.usage.CacheRead += u.CacheRead
			c.usage.CacheWrite += u.CacheWrite
			c.usage.Output += u.Output
		} else {
			c.unknown = true
		}
	case "turn.failed":
		c.running, c.completed, c.unknown = false, false, true
		if c.failure = ev.Error.v.Message; c.failure == "" {
			c.failure = "the turn failed"
		}
	case "error":
		c.lastError = ev.Message.v
	case "item.completed":
		switch i := ev.Item.v; {
		case i.Status == "declined":
			c.declined = append(c.declined, i.Command)
		case i.Type == "error":
			c.warning = i.Message
		}
	}
}

// result fills in everything but how the call ended.
func (c *codexEvents) result(req Request) Result {
	u := c.usage
	res := Result{SessionID: c.thread, OutputTokens: u.Output, CacheReadTokens: u.CacheRead, InputTokens: max(u.Input-u.CacheRead, 0)}
	if req.Price != nil && u != (codexUsage{}) {
		res.CostUSD, res.CostEstimated = req.Price.cost(u), true
		res.CostKnown = c.completed && !c.running && !c.unknown
	}
	for _, command := range c.declined {
		res.Denials = append(res.Denials, denial(req, "command", command))
	}
	return res
}

// outcome wants a completed turn as well as exit code 0, because an interrupted
// turn has no event of its own. Some failures are only on stderr.
func (c *codexEvents) outcome(exit int, stderr string, parseErr error) (Outcome, string) {
	// Codex also warns on stderr about things that didn't stop it.
	kind := codexFailure(stderr)
	if kind == Failed {
		kind = codexFailure(c.lastError)
	}
	said := c.lastError
	if said == "" {
		said = c.warning
	}
	why := strings.TrimPrefix(strings.TrimSuffix(said+"; "+stderr, "; "), "; ")
	switch {
	case c.failure != "" && !c.running:
		return codexFailure(c.failure), c.failure
	case parseErr != nil && exit == 0:
		return Failed, "its JSON output could not be read: " + parseErr.Error()
	case parseErr != nil && stderr == "":
		return Failed, fmt.Sprintf("exited %d, and its JSON output could not be read: %v", exit, parseErr)
	case parseErr != nil: // stderr says more than the first line that isn't JSON
	case c.running && exit != 0:
		return Incomplete, because(fmt.Sprintf("it ended before its turn did (exit %d)", exit), why)
	case c.running || (exit == 0 && !c.completed):
		return Incomplete, because("it ended before its turn did", why)
	}
	if exit == 0 {
		return OK, ""
	}
	return kind, because(fmt.Sprintf("exited %d", exit), why)
}

func because(what, why string) string { return strings.TrimSuffix(what+": "+why, ": ") }

var httpStatus = regexp.MustCompile(`\bstatus:? (\d{3})\b`)

// codexFailure reads the reason from Codex's message, because its events carry
// no code. Any other message is an ordinary error.
func codexFailure(message string) Outcome {
	status := ""
	if m := httpStatus.FindStringSubmatch(message); m != nil {
		status = m[1]
	}
	switch {
	case status == "429" || strings.Contains(message, "hit your usage limit"):
		return RateLimited
	case status == "401" || status == "403" || strings.Contains(message, "Not logged in"):
		return Auth
	}
	return Failed
}

// codexAnswer checks the final message of a turn that completed.
func codexAnswer(res *Result, wantJSON bool) (Outcome, string) {
	text := strings.TrimSpace(res.Text)
	switch {
	case text == "":
		return Incomplete, "there is no final message"
	case wantJSON && !json.Valid([]byte(text)):
		return Incomplete, "the final message is not the JSON that was asked for"
	case wantJSON:
		res.Structured = json.RawMessage(text)
	}
	return OK, ""
}

func codexError(r Result) error {
	what := "codex reported an error"
	switch r.Outcome {
	case RateLimited:
		what = "codex reached a usage limit; wait before running it again"
	case Auth:
		what = "codex could not sign in; run codex login, or check CODEX_API_KEY"
	case Incomplete:
		what = "codex gave no complete answer"
	}
	return fmt.Errorf("%s: %s", what, r.Detail)
}

// ultra lets the model use subagents. Which levels exist depends on the model.
var codexEfforts = []string{"low", "medium", "high", "xhigh", "max", "ultra"}

func (Codex) Supports(field, value string) error {
	switch field {
	case "access":
		if value == AccessNone {
			return fmt.Errorf("Codex always has a shell; use access: read")
		}
	case "commands":
		return fmt.Errorf("Codex runs any command inside its sandbox; leave commands out")
	case "limits.turns", "limits.usd":
		return fmt.Errorf("Codex has no such limit; use timeout")
	case "effort":
		if !slices.Contains(codexEfforts, value) {
			return fmt.Errorf("Codex takes %s", strings.Join(codexEfforts, ", "))
		}
	}
	return nil
}

func (Codex) Flags(p Policy) []string {
	var args []string
	sandbox := map[string]string{AccessRead: "read-only", AccessEdit: "workspace-write"}[p.Access]
	if sandbox != "" {
		// Without a policy of never, Codex can let another model approve
		// commands that leave the sandbox.
		args = append(args, "--ephemeral", "--sandbox", sandbox, "-c", `approval_policy="never"`, "-c", `web_search="disabled"`)
	}
	if p.Isolate {
		// --ignore-user-config covers only config.toml, and with it the trust
		// that a repository's own .codex needs. Mola puts the committed
		// guidance in the prompt, so Codex must not add AGENTS.md again.
		args = append(args, "--ignore-user-config", "--ignore-rules", "-c", "features.hooks=false", "-c", "features.apps=false",
			"-c", "skills.include_instructions=false", "-c", "project_doc_max_bytes=0")
	}
	if p.Effort != "" {
		args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", p.Effort)) // --effort needs 0.180
	}
	return args
}

// codexOption is one flag of an agent's args. For -c it is the setting's name.
type codexOption struct {
	name    string
	setting bool
}

var codexAliases = map[string]string{
	"-s": "--sandbox", "-C": "--cd", "-p": "--profile", "-m": "--model",
	"--yolo": "--dangerously-bypass-approvals-and-sandbox", "--not-so-yolo": "--approve-for-me", "--experimental-json": "--json",
}

func codexOptions(args []string) []codexOption {
	var out []codexOption
	for i, arg := range args {
		name, value, joined := strings.Cut(arg, "=")
		if len(arg) > 2 && arg[0] == '-' && arg[1] != '-' { // -sread-only, -ckey=value
			name, value, joined = arg[:2], strings.TrimPrefix(arg[2:], "="), true
		}
		if !joined && i+1 < len(args) {
			value = args[i+1]
		}
		switch name {
		case "-c", "--config":
			key, _, _ := strings.Cut(value, "=")
			out = append(out, codexOption{strings.TrimSpace(key), true})
		case "--enable", "--disable":
			out = append(out, codexOption{"features." + value, true})
		default:
			if long := codexAliases[name]; long != "" {
				name = long
			}
			if strings.HasPrefix(name, "-") {
				out = append(out, codexOption{name, false})
			}
		}
	}
	return out
}

// covers reports whether the option is one of names, or sets part of it.
func (o codexOption) covers(names []string) bool {
	return slices.ContainsFunc(names, func(n string) bool {
		return o.name == n || (o.setting && strings.HasPrefix(o.name, n+"."))
	})
}

// contains reports whether the option sets a table that has one of names in it.
// Codex then drops what Mola set there.
func (o codexOption) contains(names []string) bool {
	return o.setting && slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, o.name+".") })
}

func (o codexOption) String() string {
	if o.setting {
		return "-c " + o.name
	}
	return o.name
}

func (Codex) Conflict(p Policy, args []string, _ map[string]string) error {
	type rule struct {
		use   string
		names []string
	}
	var rules []rule
	if p.Access != "" && p.Access != AccessFull {
		rules = append(rules,
			rule{"access", []string{"--sandbox", "--approve-for-me", "--dangerously-bypass-approvals-and-sandbox", "--remote", "--cloud",
				"sandbox_mode", "default_permissions", "permissions", "approval_policy", "approvals_reviewer"}},
			// Mola compares the workdir it knows about.
			rule{"workdir", []string{"--cd", "--worktree"}},
			rule{"repos", []string{"--add-dir", "sandbox_workspace_write.writable_roots"}})
	}
	if p.Access == AccessRead {
		rules = append(rules, rule{"access", []string{"--web-search", "web_search"}})
	}
	if p.Isolate {
		rules = append(rules, rule{"isolate", []string{"--trust", "--profile", "projects", "project_doc_max_bytes",
			"features.hooks", "features.codex_hooks", "features.apps", "features.connectors", "skills.include_instructions"}})
	}
	if p.Effort != "" {
		rules = append(rules, rule{"effort", []string{"--effort", "model_reasoning_effort"}})
	}
	for _, o := range codexOptions(args) {
		for _, r := range rules {
			if o.covers(r.names) {
				return fmt.Errorf("%s in args contradicts the agent's limits; remove it and use %s", o, r.use)
			}
			if o.contains(r.names) {
				return fmt.Errorf("%s in args replaces that whole table, including what %s sets; set single keys instead, as in %s.NAME=VALUE", o, r.use, o)
			}
		}
	}
	return nil
}

// codexOpen are the options that can give an agent more than its access level,
// for example network access or tools that run outside the sandbox.
var codexOpen = []string{"--profile", "--trust", "--dangerously-bypass-hook-trust", "--web-search",
	"web_search", "tools", "sandbox_workspace_write", "mcp_servers", "hooks", "plugins", "projects", "features"}

func (Codex) Gaps(p Policy, args []string) []string {
	var out []string
	limited := p.Access != "" && p.Access != AccessFull
	if limited {
		var open []string
		for _, o := range codexOptions(args) {
			if o.covers(codexOpen) && !slices.Contains(open, o.String()) {
				open = append(open, o.String())
			}
		}
		if len(open) > 0 {
			out = append(out, strings.Join(open, ", ")+" in args can allow more than access does, or run hooks")
		}
	}
	if limited && !p.Isolate {
		out = append(out, "your Codex settings load, and the repository's if you trust it: hooks and MCP servers can run outside the sandbox")
	}
	switch p.Access {
	case AccessRead:
		out = append(out, "Codex still runs commands: its sandbox stops writes and network access, but they can read any file you can")
	case AccessEdit:
		out = append(out, "Codex runs any command inside its sandbox, which can also write to temporary directories",
			"the sandbox keeps .git read-only, so this agent can't commit")
	case AccessFull:
		out = append(out, "Mola passes no sandbox flags, so args decide what the agent may do")
	}
	return out
}
