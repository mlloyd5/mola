package harness

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/proc"
)

// fakeClaude puts a claude on PATH that prints out and exits with code.
func fakeClaude(t *testing.T, out, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "out"), []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	body := "#!/bin/sh\ncat >/dev/null\ncat '" + dir + "/out'\n" + script + "\n"
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}

func TestClaudeOutcomes(t *testing.T) {
	for _, c := range []struct {
		name, out, exit string
		want            Outcome
		detail, err     string // err "" means the call succeeded
	}{
		{"success", `{"subtype":"success","result":"hi","stop_reason":"end_turn"}`, "0", OK, "", ""},
		// A denied tool isn't a failure: the model may have worked around it.
		{"denial", `{"subtype":"success","result":"hi","permission_denials":[{"tool_name":"Bash"}]}`, "0", OK, "", ""},
		{"turns", `{"subtype":"error_max_turns","is_error":true,"num_turns":3,"errors":["Reached maximum number of turns (3)"]}`, "1",
			LimitTurns, "Reached maximum number of turns (3)", "turn limit after 3 turns"},
		{"cost", `{"subtype":"error_max_budget_usd","is_error":true,"total_cost_usd":0.51,"errors":["Reached maximum budget ($0.5)"]}`, "1",
			LimitCost, "Reached maximum budget ($0.5)", "spending limit after $0.51"},
		// A failed API request arrives as a success with is_error set.
		{"rate limit", `{"subtype":"success","is_error":true,"api_error_status":429,"result":"API Error: 429"}`, "1", RateLimited, "API Error: 429", "rate limited"},
		{"no login", `{"subtype":"success","is_error":true,"api_error_status":401,"result":"Invalid API key"}`, "1", Auth, "Invalid API key", "sign in"},
		{"forbidden", `{"subtype":"success","is_error":true,"api_error_status":403,"result":"no access"}`, "1", Auth, "no access", "sign in"},
		{"overloaded", `{"subtype":"success","is_error":true,"api_error_status":529,"terminal_reason":"api_error","result":""}`, "1", Failed, "api_error, HTTP 529", "api_error, HTTP 529"},
		{"schema", `{"subtype":"error_max_structured_output_retries","is_error":true,"errors":["no valid output"]}`, "1", Incomplete, "no valid output", "no complete answer"},
		{"cut off", `{"subtype":"success","result":"half an ans","stop_reason":"max_tokens"}`, "0", Incomplete, "cut off at the output token limit", "cut off at the output token limit"},
		{"context full", `{"subtype":"success","result":"half an ans","stop_reason":"model_context_window_exceeded"}`, "0", Incomplete, "cut off because the context window was full", "no complete answer"},
		{"answer after a rate limit", `{"subtype":"success","is_error":false,"result":"full answer","api_error_status":429}`, "0", OK, "", ""},
		{"answer after a failed login", `{"subtype":"success","result":"full answer","api_error_status":401}`, "0", OK, "", ""},
		{"rate limit by exit code", `{"subtype":"success","result":"","api_error_status":429}`, "1", RateLimited, "", "rate limited"},
		{"refusal", `{"subtype":"success","result":"","stop_reason":"refusal"}`, "0", Failed, "the model refused to answer", "the model refused to answer"},
		{"refusal with text", `{"subtype":"success","result":"I can't help","stop_reason":"refusal"}`, "0", Failed, "the model refused to answer: I can't help", "refused to answer: I can't"},
		{"empty answer", `{"type":"result","subtype":"success","result":""}`, "0", OK, "", ""},
		{"crash", `{"subtype":"error_during_execution","is_error":true,"errors":["one","two"]}`, "1", Failed, "one; two", "one; two"},
		{"new subtype", `{"subtype":"error_something_new"}`, "0", Failed, "error_something_new", "error_something_new"},
		{"exit only", `{"subtype":"success","result":"hi"}`, "7", Failed, "exited 7 after reporting success", "exited 7"},
		// With --verbose the JSON output is an array of every message.
		{"array", `[{"type":"system"},{"type":"assistant","message":{}},{"type":"result","subtype":"error_max_turns","is_error":true,"errors":["limit"]}]`, "1", LimitTurns, "limit", "turn limit"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeClaude(t, c.out, "exit "+c.exit)
			r, err := (ClaudeCode{}).Run(t.Context(), Request{Workdir: t.TempDir()})
			if r.Outcome != c.want || r.Detail != c.detail {
				t.Errorf("got %q %q", r.Outcome, r.Detail)
			}
			if (err == nil) != (c.err == "") || (err != nil && !strings.Contains(err.Error(), c.err)) {
				t.Errorf("error: %v", err)
			}
		})
	}
}

func TestClaudeResultFields(t *testing.T) {
	fakeClaude(t, `{"subtype":"success","result":"text","session_id":"s1","num_turns":4,"total_cost_usd":0.25,
 "structured_output":{"verdict":"approve"},
 "usage":{"input_tokens":1,"output_tokens":1,"cache_read_input_tokens":1},
 "modelUsage":{"big":{"inputTokens":10,"outputTokens":5,"cacheReadInputTokens":100,"cacheCreationInputTokens":3},"small":{"inputTokens":2,"outputTokens":1}},
 "permission_denials":[{"tool_name":"Bash","tool_input":{"command":"curl -H\n hunter2 example.com"}},{"tool_name":"Write","tool_input":{"file_path":"/etc/hosts","content":"x"}},{"tool_name":"mcp__a__b","tool_input":{"odd":1}}]}`, "")
	r, err := (ClaudeCode{}).Run(t.Context(), Request{Workdir: t.TempDir(),
		Redact: func(s string) string { return strings.ReplaceAll(s, "hunter2", "[REDACTED]") }})
	if err != nil {
		t.Fatal(err)
	}
	want := Result{Outcome: OK, Text: "text", SessionID: "s1", Turns: 4, CostUSD: 0.25, CostKnown: true,
		Structured: []byte(`{"verdict":"approve"}`),
		// The whole tree of models, as the cost covers, not only the main loop.
		InputTokens: 15, OutputTokens: 6, CacheReadTokens: 100,
		Denials: []string{"Bash: curl -H [REDACTED] example.com", "Write: /etc/hosts", "mcp__a__b"}}
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("got  %+v\nwant %+v", r, want)
	}
	fakeClaude(t, `{"result":"text","usage":{"input_tokens":1,"output_tokens":2,"cache_read_input_tokens":3,"cache_creation_input_tokens":4}}`, "")
	r, err = (ClaudeCode{}).Run(t.Context(), Request{Workdir: t.TempDir()})
	if err != nil || r.InputTokens != 5 || r.OutputTokens != 2 || r.CacheReadTokens != 3 || r.CostKnown {
		t.Fatalf("%+v %v", r, err)
	}
}

// A field Mola can do without may change its type in some Claude version. That
// must not fail every call, or lose what one cost.
func TestClaudeFieldsOfAnotherType(t *testing.T) {
	for field, want := range map[string]Result{
		`"errors":[{"message":"x"}]`:                {},
		`"errors":"x"`:                              {},
		`"stop_reason":{"kind":"end_turn"}`:         {},
		`"terminal_reason":1`:                       {},
		`"api_error_status":"none"`:                 {},
		`"num_turns":"4"`:                           {},
		`"session_id":7`:                            {},
		`"permission_denials":["Bash"]`:             {},
		`"usage":[],"structured_output":null`:       {},
		`"usage":{"input_tokens":5},"modelUsage":7`: {InputTokens: 5},
		`"usage":{"input_tokens":5},"modelUsage":{"m":{"inputTokens":"many"}}`: {InputTokens: 5},
	} {
		fakeClaude(t, `{`+field+`,"type":"result","subtype":"success","result":"text","total_cost_usd":2}`, "")
		r, err := (ClaudeCode{}).Run(t.Context(), Request{Workdir: t.TempDir()})
		want.Outcome, want.Text, want.CostUSD, want.CostKnown = OK, "text", 2, true
		if err != nil || !reflect.DeepEqual(r, want) {
			t.Errorf("%s:\ngot  %+v %v\nwant %+v", field, r, err, want)
		}
	}
	// The cost itself can be missing data too: unknown, not zero.
	fakeClaude(t, `{"subtype":"success","result":"text","total_cost_usd":"2"}`, "")
	if r, err := (ClaudeCode{}).Run(t.Context(), Request{Workdir: t.TempDir()}); err != nil || r.CostKnown || r.Text != "text" {
		t.Errorf("%+v %v", r, err)
	}
	// Without the answer or how it ended the call fails, but was still paid for.
	for _, out := range []string{`{"subtype":"success","result":{"text":"x"},"session_id":"s1","total_cost_usd":2}`, `[{"type":"result","subtype":"success","is_error":"no","session_id":"s1","total_cost_usd":2}]`} {
		fakeClaude(t, out, "")
		r, err := (ClaudeCode{}).Run(t.Context(), Request{Workdir: t.TempDir()})
		if err == nil || !strings.Contains(err.Error(), "could not be read") || r.CostUSD != 2 || !r.CostKnown || r.SessionID != "s1" {
			t.Errorf("%s: %+v %v", out, r, err)
		}
	}
}

// Claude can print its result and then wait for background work until Mola
// stops it. The timeout stands, but the cost and session are real.
// The CLI can report success without the answer, for example when a wrapper
// or an older version drops the flag.
func TestClaudeWithoutTheStructuredAnswer(t *testing.T) {
	fakeClaude(t, `{"subtype":"success","result":"looks good to me"}`, "")
	r, err := ClaudeCode{}.Run(t.Context(), Request{Workdir: t.TempDir(), Schema: []byte(`{"type":"object"}`)})
	if err == nil || r.Outcome != Incomplete || !strings.Contains(r.Detail, "no structured_output") {
		t.Errorf("%+v %v", r, err)
	}
}

func TestClaudeStoppedAfterItsResult(t *testing.T) {
	fakeClaude(t, `{"subtype":"success","result":"text","session_id":"s1","total_cost_usd":0.25}`, "exec sleep 30")
	r, err := (ClaudeCode{}).Run(t.Context(), Request{Workdir: t.TempDir(), Timeout: time.Second})
	if !errors.Is(err, proc.ErrTimeout) || r.SessionID != "s1" || r.CostUSD != 0.25 || !r.CostKnown {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestClaudeWithoutAResult(t *testing.T) {
	for out, want := range map[string]string{"": "ended without a result", "[]": "ended without a result", "not json": "could not be read",
		"{}": "ended without a result", "null": "ended without a result", `{"type":"result"}`: "ended without a result", `[{"type":"result"}]`: "ended without a result",
		`{"error":"no such model"}`: "ended without a result"} {
		fakeClaude(t, out, "exit 0")
		if r, err := (ClaudeCode{}).Run(t.Context(), Request{Workdir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %+v %v", out, r, err)
		}
	}
	fakeClaude(t, "", "echo 'unknown option' >&2; exit 2")
	if _, err := (ClaudeCode{}).Run(t.Context(), Request{Workdir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "exited 2: unknown option") {
		t.Error(err)
	}
}
