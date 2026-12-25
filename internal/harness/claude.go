package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/mlloyd5/mola/internal/proc"
)

// ClaudeCode runs `claude -p --output-format json` with the prompt on stdin.
type ClaudeCode struct{}

// Argv is the command that Run starts.
func (ClaudeCode) Argv(req Request) []string {
	args := []string{"claude", "-p", "--output-format", "json"}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	args = append(args, ClaudeCode{}.Flags(req.Policy)...)
	if len(req.Schema) > 0 {
		args = append(args, "--json-schema", string(req.Schema))
	}
	args = append(args, addDirs(req.Dirs)...)
	return append(args, req.Args...)
}

func (ClaudeCode) Run(ctx context.Context, req Request) (Result, error) {
	argv := ClaudeCode{}.Argv(req)
	unset := req.Unset
	if req.Policy.Effort != "" {
		unset = append(unset[:len(unset):len(unset)], claudeEffortEnv)
	}
	r, err := proc.Run(ctx, proc.Cmd{Name: argv[0], Args: argv[1:], Dir: req.Workdir, Env: req.Env, Unset: unset,
		Stdin: strings.NewReader(req.Prompt), Timeout: req.Timeout, Whole: true})
	out, parseErr := readClaude(r.Stdout)
	res := out.result(req)
	if err != nil {
		// Claude can print its result and still be waiting for background work
		// when Mola stops it. What it reported by then was really spent.
		return res, fmt.Errorf("claude: %w", err)
	}
	if parseErr != nil {
		if r.ExitCode != 0 {
			return res, req.errWithOutput("claude", r)
		}
		return res, parseErr
	}
	res.Outcome, res.Detail = out.outcome(r.ExitCode)
	if res.Outcome == OK && len(req.Schema) > 0 && res.Structured == nil {
		res.Outcome, res.Detail = Incomplete, "it has no structured_output, although a schema was asked for"
	}
	res.Detail = req.quote(res.Detail)
	if res.Outcome == OK {
		return res, nil
	}
	return res, claudeError(res)
}

// claudeResult is the part of Claude's final message that Mola uses. A stop at
// a limit has errors and no result. A failed API request has the subtype
// "success" with is_error set, and its message in result. These three fields
// decide whether there is an answer, so they must be readable.
type claudeResult struct {
	Subtype        string
	IsError        bool `json:"is_error"`
	Result         string
	Errors         optional[[]string]
	StopReason     optional[string]   `json:"stop_reason"`
	TerminalReason optional[string]   `json:"terminal_reason"`
	APIStatus      optional[int]      `json:"api_error_status"`
	SessionID      optional[string]   `json:"session_id"`
	Turns          optional[int]      `json:"num_turns"`
	CostUSD        optional[*float64] `json:"total_cost_usd"`
	Usage          optional[claudeUsage]
	ModelUsage     optional[map[string]claudeModelUsage]
	Denials        optional[[]claudeDenial] `json:"permission_denials"`
	Structured     json.RawMessage          `json:"structured_output"`
}

type claudeUsage struct {
	Input         int64 `json:"input_tokens"`
	Output        int64 `json:"output_tokens"`
	CacheRead     int64 `json:"cache_read_input_tokens"`
	CacheCreation int64 `json:"cache_creation_input_tokens"`
}

type claudeModelUsage struct {
	InputTokens, OutputTokens, CacheReadInputTokens, CacheCreationInputTokens int64
}

type claudeDenial struct {
	Tool  string          `json:"tool_name"`
	Input json.RawMessage `json:"tool_input"`
}

// optional is a field Mola can do without. One of an unexpected type counts as
// missing, so a change in one detail of the format can't fail every call.
type optional[T any] struct{ v T }

func (o *optional[T]) UnmarshalJSON(b []byte) error {
	var v T
	if json.Unmarshal(b, &v) == nil {
		o.v = v
	}
	return nil
}

var errNoResult = errors.New("claude ended without a result; run the same command by hand to see why")

func readClaude(stdout string) (claudeResult, error) {
	text := bytes.TrimSpace([]byte(stdout))
	if len(text) == 0 {
		return claudeResult{}, errNoResult
	}
	if text[0] != '[' {
		return decodeClaude(text)
	}
	// With --verbose, the output is an array of every message. Decode only the
	// last result: the others have fields of the same names and other types.
	var messages []json.RawMessage
	if err := json.Unmarshal(text, &messages); err != nil {
		return claudeResult{}, unreadable(err)
	}
	for i := len(messages) - 1; i >= 0; i-- {
		var kind struct{ Type string }
		if json.Unmarshal(messages[i], &kind) == nil && kind.Type == "result" {
			return decodeClaude(messages[i])
		}
	}
	return claudeResult{}, errNoResult
}

// decodeClaude returns what it could read even with an error. The call's cost
// and session are real whether or not its answer is usable.
func decodeClaude(message []byte) (claudeResult, error) {
	var out claudeResult
	if err := json.Unmarshal(message, &out); err != nil {
		return out, unreadable(err)
	}
	// Any JSON object decodes. One that says neither how the call ended nor
	// what the answer was isn't a result.
	if out.Subtype == "" && out.Result == "" && !out.IsError {
		return out, errNoResult
	}
	return out, nil
}

func unreadable(err error) error {
	return fmt.Errorf("claude: its JSON output could not be read: %w", err)
}

// result fills in everything but how the call ended.
func (c claudeResult) result(req Request) Result {
	res := Result{Text: c.Result, SessionID: c.SessionID.v, Turns: c.Turns.v}
	if len(c.Structured) > 0 && string(c.Structured) != "null" {
		res.Structured = c.Structured
	}
	if c.CostUSD.v != nil && *c.CostUSD.v >= 0 {
		res.CostUSD, res.CostKnown = *c.CostUSD.v, true
	}
	// Tokens written to the cache were not read from it, so they are input.
	// usage covers only the main loop. modelUsage covers subagents too, as the
	// cost does.
	res.InputTokens, res.OutputTokens, res.CacheReadTokens = c.Usage.v.Input+c.Usage.v.CacheCreation, c.Usage.v.Output, c.Usage.v.CacheRead
	if len(c.ModelUsage.v) > 0 {
		res.InputTokens, res.OutputTokens, res.CacheReadTokens = 0, 0, 0
		for _, m := range c.ModelUsage.v {
			res.InputTokens += m.InputTokens + m.CacheCreationInputTokens
			res.OutputTokens += m.OutputTokens
			res.CacheReadTokens += m.CacheReadInputTokens
		}
	}
	for _, d := range c.Denials.v {
		res.Denials = append(res.Denials, denial(req, d.Tool, denialSubject(d.Input)))
	}
	return res
}

// outcome maps Claude's several ways of reporting a failure to one word and
// the CLI's own explanation. The first match wins.
func (c claudeResult) outcome(exit int) (Outcome, string) {
	detail := strings.Join(c.Errors.v, "; ")
	if detail == "" {
		detail = strings.TrimSpace(c.Result)
	}
	failed := c.IsError || (c.Subtype != "" && c.Subtype != "success")
	switch {
	case c.Subtype == "error_max_turns":
		return LimitTurns, detail
	case c.Subtype == "error_max_budget_usd":
		return LimitCost, detail
	case (failed || exit != 0) && c.APIStatus.v == 429:
		return RateLimited, detail
	case (failed || exit != 0) && (c.APIStatus.v == 401 || c.APIStatus.v == 403):
		return Auth, detail
	case c.Subtype == "error_max_structured_output_retries":
		return Incomplete, detail
	case c.StopReason.v == "max_tokens":
		return Incomplete, "cut off at the output token limit"
	case c.StopReason.v == "model_context_window_exceeded":
		return Incomplete, "cut off because the context window was full"
	case c.StopReason.v == "refusal":
		// The subtype alone may still say success.
		return Failed, strings.TrimSuffix("the model refused to answer: "+detail, ": ")
	case failed:
		if detail == "" {
			detail = c.cause()
		}
		return Failed, detail
	case exit != 0:
		return Failed, fmt.Sprintf("exited %d after reporting success", exit)
	}
	return OK, ""
}

// cause is the best description left when Claude gives no message.
func (c claudeResult) cause() string {
	cause := c.TerminalReason.v
	if cause == "" {
		cause = c.Subtype
	}
	if c.APIStatus.v != 0 {
		cause += fmt.Sprintf(", HTTP %d", c.APIStatus.v)
	}
	return cause
}

func claudeError(r Result) error {
	var what string
	switch r.Outcome {
	case LimitTurns:
		turns := "turns"
		if r.Turns == 1 {
			turns = "turn"
		}
		what = fmt.Sprintf("claude reached its turn limit after %d %s; raise it or give the agent less to do", r.Turns, turns)
	case LimitCost:
		what = fmt.Sprintf("claude reached its spending limit after $%.2f; raise it or give the agent less to do", r.CostUSD)
	case RateLimited:
		what = "claude was rate limited; wait before running it again"
	case Auth:
		what = "claude could not sign in; run claude to log in, or check its API key"
	case Incomplete:
		what = "claude gave no complete answer"
	default:
		what = "claude reported an error"
	}
	if r.Detail == "" {
		return errors.New(what)
	}
	return fmt.Errorf("%s: %s", what, r.Detail)
}

// denialSubject picks the one input that identifies a tool call. The rest can
// be long, such as the text of a file.
func denialSubject(input json.RawMessage) string {
	var in map[string]any
	json.Unmarshal(input, &in)
	for _, key := range []string{"command", "file_path", "path", "url", "query", "pattern"} {
		if v, ok := in[key].(string); ok {
			return v
		}
	}
	return ""
}

// denial describes a refused tool call in one line.
func denial(req Request, tool, subject string) string {
	subject = strings.Join(strings.Fields(req.redact(subject)), " ")
	if len(subject) > 200 {
		subject = strings.ToValidUTF8(subject[:200], "") + "…"
	}
	return strings.TrimSuffix(tool+": "+subject, ": ")
}
