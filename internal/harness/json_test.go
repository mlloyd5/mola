package harness

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestPiFinalTurn(t *testing.T) {
	input := `{"type":"session","id":"s"}
{"type":"message_end","message":{"role":"system","content":"instructions"}}
{"type":"message_end","message":{"role":"assistant","stopReason":"toolUse","usage":{"cost":{"total":0.25}}}}
{"type":"message_end","message":{"role":"toolResult","content":"` + strings.Repeat("x", 128*1024) + `"}}
{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"transient"}}
{"type":"message_update","usage":{"cost":{"total":0.5}}}
{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"thinking","text":"ignore"},{"type":"text","text":"ans"},{"type":"text","text":"wer"}],"usage":{"cost":{"total":0.5}}}}
{"type":"turn_end","message":{"role":"assistant","usage":{"cost":{"total":0.5}}}}
{"type":"agent_settled","aborted":false}`
	var r Result
	if err := readPi(json.NewDecoder(strings.NewReader(input)), &r); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r, Result{SessionID: "s", Text: "answer", CostUSD: 0.75}) {
		t.Fatalf("result: %+v", r)
	}
}

func TestOpenCodeFinalStep(t *testing.T) {
	input := `{"type":"step_start","sessionID":"s"}
{"type":"text","part":{"text":"checking"}}
{"type":"step_finish","part":{"reason":"tool-calls","cost":0.25}}
{"type":"step_start"}
{"type":"reasoning","part":{"text":"ignore"}}
{"type":"text","part":{"text":"answer"}}
{"type":"step_finish","part":{"reason":"stop","cost":0.5}}`
	var r Result
	if err := readOpenCode(json.NewDecoder(strings.NewReader(input)), &r); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r, Result{SessionID: "s", Text: "answer", CostUSD: 0.75, CostKnown: true}) {
		t.Fatalf("result: %+v", r)
	}
}

func TestJSONFailures(t *testing.T) {
	for _, tc := range []struct{ name, events, want string }{
		{"pi", `{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"rate limited"}}`, "rate limited"},
		{"pi", `{"type":"agent_settled","aborted":true}`, "aborted"},
		{"pi", `{"type":"message_end","message":{"role":"assistant","stopReason":"length"}}`, "length"},
		{"opencode", `{"type":"text","part":{"text":"partial"}}`, "no final answer"},
		{"opencode", `{"type":"error","error":{"message":"model unavailable"}}`, "model unavailable"},
		{"opencode", `{"type":`, "unexpected EOF"},
	} {
		parse := readPi
		if tc.name == "opencode" {
			parse = readOpenCode
		}
		if err := parse(json.NewDecoder(strings.NewReader(tc.events)), &Result{}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: wanted %q, got %v", tc.name, tc.want, err)
		}
	}
}

func TestJSONNonzeroExitKeepsReportedCost(t *testing.T) {
	r, err := runJSON(context.Background(), Request{}, []string{"sh", "-c", `
echo '{"type":"text","part":{"text":"answer"}}'
echo '{"type":"step_finish","part":{"reason":"stop","cost":0.25}}'
echo "failed" >&2
exit 3`}, readOpenCode)
	if err == nil || !strings.Contains(err.Error(), "exited 3") || r.CostUSD != 0.25 {
		t.Fatalf("result=%+v err=%v", r, err)
	}
}
