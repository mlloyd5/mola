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

func (ClaudeCode) Run(ctx context.Context, req Request) (Result, error) {
	args := []string{"-p", "--output-format", "json"}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	args = append(args, addDirs(req.Dirs)...)
	args = append(args, req.Args...)
	r, err := proc.Run(ctx, proc.Cmd{Name: "claude", Args: args, Dir: req.Workdir, Env: req.Env,
		Stdin: strings.NewReader(req.Prompt), Timeout: req.Timeout})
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
	res.Detail = req.quote(res.Detail)
	if res.Outcome == OK {
		return res, nil
	}
	return res, claudeError(res)
}

// claudeResult is the part of Claude's final message that Mola uses. A stop at
// a limit has errors and no result. A failed API request has the subtype
// "success" with is_error set, and its message in result.
type claudeResult struct {
	Type           string
	Subtype        string
	IsError        bool `json:"is_error"`
	Result         string
	Errors         []string
	StopReason     string   `json:"stop_reason"`
	TerminalReason string   `json:"terminal_reason"`
	APIStatus      int      `json:"api_error_status"`
	SessionID      string   `json:"session_id"`
	Turns          int      `json:"num_turns"`
	CostUSD        *float64 `json:"total_cost_usd"`
	Usage          struct {
		Input         int64 `json:"input_tokens"`
		Output        int64 `json:"output_tokens"`
		CacheRead     int64 `json:"cache_read_input_tokens"`
		CacheCreation int64 `json:"cache_creation_input_tokens"`
	}
	ModelUsage map[string]struct {
		InputTokens, OutputTokens, CacheReadInputTokens, CacheCreationInputTokens int64
	}
	Denials []struct {
		Tool  string          `json:"tool_name"`
		Input json.RawMessage `json:"tool_input"`
	} `json:"permission_denials"`
	Structured json.RawMessage `json:"structured_output"`
}

func readClaude(stdout string) (claudeResult, error) {
	none := errors.New("claude ended without a result; run the same command by hand to see why")
	text := bytes.TrimSpace([]byte(stdout))
	if len(text) == 0 {
		return claudeResult{}, none
	}
	var out claudeResult
	if text[0] != '[' {
		if err := json.Unmarshal(text, &out); err != nil {
			return claudeResult{}, fmt.Errorf("claude: its JSON output could not be read: %w", err)
		}
		return out, nil
	}
	// With --verbose, the output is an array of every message. Decode only the
	// last result: the others have fields of the same names and other types.
	var messages []json.RawMessage
	if err := json.Unmarshal(text, &messages); err != nil {
		return claudeResult{}, fmt.Errorf("claude: its JSON output could not be read: %w", err)
	}
	for i := len(messages) - 1; i >= 0; i-- {
		var kind struct{ Type string }
		if json.Unmarshal(messages[i], &kind) != nil || kind.Type != "result" {
			continue
		}
		if err := json.Unmarshal(messages[i], &out); err != nil {
			return claudeResult{}, fmt.Errorf("claude: its JSON output could not be read: %w", err)
		}
		return out, nil
	}
	return claudeResult{}, none
}

// result fills in everything but how the call ended.
func (c claudeResult) result(req Request) Result {
	res := Result{Text: c.Result, SessionID: c.SessionID, Turns: c.Turns}
	if len(c.Structured) > 0 && string(c.Structured) != "null" {
		res.Structured = c.Structured
	}
	if c.CostUSD != nil && *c.CostUSD >= 0 {
		res.CostUSD, res.CostKnown = *c.CostUSD, true
	}
	// Tokens written to the cache were not read from it, so they are input.
	// usage covers only the main loop. modelUsage covers subagents too, as the
	// cost does.
	res.InputTokens, res.OutputTokens, res.CacheReadTokens = c.Usage.Input+c.Usage.CacheCreation, c.Usage.Output, c.Usage.CacheRead
	if len(c.ModelUsage) > 0 {
		res.InputTokens, res.OutputTokens, res.CacheReadTokens = 0, 0, 0
		for _, m := range c.ModelUsage {
			res.InputTokens += m.InputTokens + m.CacheCreationInputTokens
			res.OutputTokens += m.OutputTokens
			res.CacheReadTokens += m.CacheReadInputTokens
		}
	}
	for _, d := range c.Denials {
		res.Denials = append(res.Denials, denial(req, d.Tool, d.Input))
	}
	return res
}

// outcome maps Claude's several ways of reporting a failure to one word and
// the CLI's own explanation. The first match wins.
func (c claudeResult) outcome(exit int) (Outcome, string) {
	detail := strings.Join(c.Errors, "; ")
	if detail == "" {
		detail = strings.TrimSpace(c.Result)
	}
	switch {
	case c.Subtype == "error_max_turns":
		return LimitTurns, detail
	case c.Subtype == "error_max_budget_usd":
		return LimitCost, detail
	case c.APIStatus == 429:
		return RateLimited, detail
	case c.APIStatus == 401 || c.APIStatus == 403:
		return Auth, detail
	case c.Subtype == "error_max_structured_output_retries":
		return Incomplete, detail
	case c.StopReason == "max_tokens":
		return Incomplete, "cut off at the output token limit"
	case c.IsError || (c.Subtype != "" && c.Subtype != "success"):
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
	cause := c.TerminalReason
	if cause == "" {
		cause = c.Subtype
	}
	if c.APIStatus != 0 {
		cause += fmt.Sprintf(", HTTP %d", c.APIStatus)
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

// denial names a refused tool call by the one input that identifies it. The
// rest can be long, such as the text of a file.
func denial(req Request, tool string, input json.RawMessage) string {
	var in map[string]any
	json.Unmarshal(input, &in)
	for _, key := range []string{"command", "file_path", "path", "url", "query", "pattern"} {
		if v, ok := in[key].(string); ok {
			v = strings.Join(strings.Fields(req.redact(v)), " ")
			if len(v) > 200 {
				v = strings.ToValidUTF8(v[:200], "") + "…"
			}
			return tool + ": " + v
		}
	}
	return tool
}
