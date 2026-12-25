package store

import (
	"fmt"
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

// Tools color what they print, and a color code ends in a letter.
func TestColoredTokensAreNotSaved(t *testing.T) {
	ctx := t.Context()
	s, _ := openT(t)
	s.Secrets = secret.New(nil, nil)
	key := "\x1b[31mgh" + "p_" + strings.Repeat("aB3d", 9) + "\x1b[0m"
	started(t, s, "r")
	h := HookResult{RunID: "r", Seq: 1, On: "after", Name: "h", Attempt: 1}
	if err := s.StartHook(ctx, h); err != nil {
		t.Fatal(err)
	}
	h.Status, h.Reason = HookRefused, "the diff has "+key
	if err := s.EndHook(ctx, h); err != nil {
		t.Fatal(err)
	}
	hooks, err := s.HookResults(ctx, "r")
	if err != nil || len(hooks) != 1 || strings.Contains(hooks[0].Reason, "aB3d") || !strings.Contains(hooks[0].Reason, "[REDACTED:github-token]") {
		t.Errorf("%+v %v", hooks, err)
	}
	found, err := s.AddReports(ctx, "r", 1, "s", []Report{{Agent: "a", Complete: true, Findings: []Finding{{Severity: "low", Title: "leaks " + key, File: "a.go", Body: "see " + key}}}})
	if err != nil || strings.Contains(fmt.Sprint(found), "aB3d") {
		t.Errorf("%+v %v", found, err)
	}
}
