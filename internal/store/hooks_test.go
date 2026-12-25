package store

import (
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/secret"
)

func TestHookResults(t *testing.T) {
	ctx := t.Context()
	s, _ := openT(t)
	s.Secrets = secret.New([]string{"DEMO_PASSWORD=learned-canary-value"}, nil)
	started(t, s, "r")
	h := HookResult{RunID: "r", Seq: 1, Branch: -1, Step: "x", On: "after", Name: "tests", Check: "test", Level: "project", Attempt: 2}
	if err := s.StartHook(ctx, h); err != nil {
		t.Fatal(err)
	}
	h.Status, h.Exit, h.Reason = HookRefused, 1, "FAIL with learned-canary-value"
	if err := s.EndHook(ctx, h); err != nil {
		t.Fatal(err)
	}
	h.Name = "lost"
	if err := s.StartHook(ctx, h); err != nil {
		t.Fatal(err)
	}
	h.Name = "asked"
	h.Check = "learned-canary-value" // as an event could fill in a template
	if err := s.StartHook(ctx, h); err != nil {
		t.Fatal(err)
	}
	done := time.Now()
	if err := s.FinishRun(ctx, &Run{ID: "r", Status: StatusFailed, FinishedAt: &done}); err != nil {
		t.Fatal(err)
	}
	h.Name = "late"
	if err := s.StartHook(ctx, h); err == nil || !strings.Contains(err.Error(), "no longer active") {
		t.Fatal(err)
	}
	got, err := s.HookResults(ctx, "r")
	if err != nil || len(got) != 3 {
		t.Fatal(got, err)
	}
	if g := got[0]; g.Status != "refused" || g.Exit != 1 || g.Check != "test" || g.Attempt != 2 || g.Finished == "" || g.Reason != "FAIL with [REDACTED:env DEMO_PASSWORD]" {
		t.Errorf("%+v", g)
	}
	if g := got[1]; g.Status != "interrupted" || g.Exit != -1 || g.Finished == "" {
		t.Errorf("%+v", g)
	}
	if g := got[2]; g.Check != "[REDACTED:env DEMO_PASSWORD]" {
		t.Errorf("%+v", g)
	}
}
