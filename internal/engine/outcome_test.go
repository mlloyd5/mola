package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/harness"
	"github.com/mlloyd5/mola/internal/proc"
	"github.com/mlloyd5/mola/internal/store"
)

func onlyCall(t *testing.T, e *Engine, run string) store.Invocation {
	t.Helper()
	calls, err := e.Store.Invocations(t.Context(), run)
	must(t, err)
	if len(calls) != 1 {
		t.Fatalf("%d calls", len(calls))
	}
	return calls[0]
}

func TestCallOutcome(t *testing.T) {
	errStopped := errors.New("stopped by operator")
	stopped, cancel := context.WithCancelCause(t.Context())
	cancel(errStopped)
	signalled, cancelAll := context.WithCancel(t.Context())
	cancelAll()
	for _, c := range []struct {
		name   string
		ctx    context.Context
		r      harness.Result
		err    error
		want   harness.Outcome
		detail string
	}{
		{"silent adapter", t.Context(), harness.Result{}, nil, "ok", ""},
		{"silent failure", t.Context(), harness.Result{}, errors.New("broke"), "error", "broke"},
		{"adapter knows", t.Context(), harness.Result{Outcome: harness.LimitTurns, Detail: "30"}, errors.New("broke"), "limit_turns", "30"},
		{"wrongly ok", t.Context(), harness.Result{Outcome: harness.OK}, errors.New("broke"), "error", "broke"},
		{"timeout", t.Context(), harness.Result{Outcome: harness.OK}, fmt.Errorf("x: %w", proc.ErrTimeout), "timeout", "stopped at its 1m0s timeout"},
		// It ran out of time first; the operator stopped the run while it exited.
		{"timeout then stop", stopped, harness.Result{}, proc.ErrTimeout, "timeout", "stopped at its 1m0s timeout"},
		{"stopped", stopped, harness.Result{}, fmt.Errorf("x: %w", errStopped), "cancelled", "stopped by operator"},
		{"mola stopped", signalled, harness.Result{}, context.Canceled, "cancelled", "Mola was stopped: context canceled"},
		// These ended by themselves just before the run was stopped.
		{"answer in time", stopped, harness.Result{}, nil, "ok", ""},
		{"failure in time", stopped, harness.Result{Outcome: harness.Auth, Detail: "no key"}, errors.New("broke"), "auth", "no key"},
	} {
		if got, detail := callOutcome(c.ctx, c.r, c.err, time.Minute); got != c.want || detail != c.detail {
			t.Errorf("%s: got %q %q", c.name, got, detail)
		}
	}
}

func TestLimitStopIsExplained(t *testing.T) {
	bin := t.TempDir()
	must(t, os.WriteFile(filepath.Join(bin, "claude"), []byte(`#!/bin/sh
cat >/dev/null
echo '{"type":"result","subtype":"error_max_turns","is_error":true,"num_turns":3,"session_id":"s1","total_cost_usd":0.4,"errors":["Reached maximum number of turns (3)"],"permission_denials":[{"tool_name":"Bash","tool_input":{"command":"git push"}}]}'
exit 1
`), 0700))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	e, fl := setupProject(t, "agents: {a: {harness: claude-code}}", "steps:\n x: {agent: a, prompt: hi}\n")
	r, _ := runFlow(t, e, fl, nil)
	if r.Status != store.StatusFailed || r.CostUSD != .4 || !strings.Contains(r.Error, "turn limit after 3 turns") || !strings.Contains(r.Error, "Reached maximum number of turns (3)") {
		t.Fatalf("%+v", r)
	}
	c := onlyCall(t, e, r.ID)
	if c.Outcome != "limit_turns" || c.Turns != 3 || c.SessionID != "s1" || !c.Known || c.Detail != "Reached maximum number of turns (3)" || len(c.Denials) != 1 || c.Denials[0] != "Bash: git push" {
		t.Fatalf("%+v", c)
	}
}

const slowAgent = "agents: {a: {harness: slow}}\nharnesses: {slow: {command: [sleep, '30']}}\n"

func TestTimeoutAndMaxDurationAreToldApart(t *testing.T) {
	e, fl := setupProject(t, slowAgent, "steps:\n x: {agent: a, prompt: hi, timeout: 300ms}\n")
	r, _ := runFlow(t, e, fl, nil)
	if c := onlyCall(t, e, r.ID); r.Status != store.StatusFailed || c.Outcome != "timeout" || c.Detail != "stopped at its 300ms timeout" {
		t.Fatalf("%+v %+v", r, c)
	}
	e, fl = setupProject(t, slowAgent, "limits: {max_duration: 300ms}\nsteps:\n x: {agent: a, prompt: hi}\n")
	r, _ = runFlow(t, e, fl, nil)
	if c := onlyCall(t, e, r.ID); r.Status != store.StatusLimit || c.Outcome != "cancelled" || c.Detail != "max_duration 300ms exceeded" {
		t.Fatalf("%+v %+v", r, c)
	}
}

func TestPromptsAreSavedUnlessTurnedOff(t *testing.T) {
	const flow = "steps:\n x: {agent: a, prompt: 'hello {{ .Event.name }}'}\n"
	for settings, want := range map[string]string{"": "hello ada", "settings: {log: {prompts: false}}\n": ""} {
		e, fl := setupProject(t, settings+"agents: {a: {harness: echo}}\n", flow)
		r, _ := runFlow(t, e, fl, map[string]any{"name": "ada"})
		wantSucceeded(t, r)
		prompts, err := e.Store.Prompts(t.Context(), r.ID)
		must(t, err)
		if c := onlyCall(t, e, r.ID); c.PromptHash == "" || prompts[c.PromptHash] != want {
			t.Errorf("%q: %v", settings, prompts)
		}
	}
}
