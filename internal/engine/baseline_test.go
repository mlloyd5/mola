package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMeasuredPromotionAndRollback(t *testing.T) {
	e, fl, _ := experimentFixture(t)
	ctx := t.Context()
	pa := fl.Step("attempt").Parallel
	pa.MeasureSeed, pa.AutoPromote, pa.EvaluationVersion = true, true, "test-v1"
	round := func(delta int) string {
		t.Helper()
		r, _ := runFlow(t, e, fl, map[string]any{"delta": delta})
		wantSucceeded(t, r)
		return r.ID
	}
	check := func(id string, generation int, score float64) {
		t.Helper()
		x, err := e.Store.Experiment(ctx, pa.Experiment)
		must(t, err)
		if x.Generation != generation || x.Accepted != id || x.Score == nil || *x.Score != score || *x.SeedScore != 10 {
			t.Fatalf("unexpected baseline: %+v", x)
		}
	}
	round(-3)
	check("", 0, 10)
	a := round(1) + ":1:1"
	check(a, 1, 12)
	pa.AutoPromote = false
	stale := round(3)
	pa.AutoPromote = true
	b := round(1) + ":1:1"
	check(b, 2, 14)
	round(9) // score improved but fails verification
	check(b, 2, 14)
	if err := e.Rollback(ctx, pa.Experiment, stale+":1:1"); err == nil {
		t.Fatal("rolled back to unaccepted attempt")
	}
	must(t, e.Rollback(ctx, pa.Experiment, a))
	check(a, 3, 12)
	if _, err := e.Promote(ctx, stale, 1); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("ABA promotion: %v", err)
	}
	must(t, e.Rollback(ctx, pa.Experiment, "seed"))
	check("", 4, 10)
	h, err := e.Store.History(ctx, pa.Experiment)
	must(t, err)
	if len(h.Reviews) != 5 || h.Reviews[0].Stage != "improvement" || h.Reviews[1].Outcome != "accepted" || h.Reviews[2].Source != "auto" || h.Reviews[3].Stage != "verification" || h.Reviews[4].Stage != "baseline" {
		t.Fatal(h.Reviews)
	}
	if len(h.Changes) != 4 || h.Changes[2].Action != "rollback" || h.Changes[3].Previous != a || len(h.Measurements) != 4 || string(h.Measurements[0].Samples) != "[10,10,10]" {
		t.Fatalf("%+v", h)
	}
	cs, err := e.Store.RunCandidates(ctx, strings.Split(a, ":")[0])
	must(t, err)
	must(t, os.WriteFile(cs[1].Patch, []byte("bad"), 0600))
	if err := e.Rollback(ctx, pa.Experiment, a); err == nil {
		t.Fatal("tampered rollback")
	}
	check("", 4, 10)
}

func TestFailedRollbackSaysWhy(t *testing.T) {
	e, fl, _ := experimentFixture(t)
	pa := fl.Step("attempt").Parallel
	say := filepath.Join(t.TempDir(), "say")
	pa.Verify = "test ! -e " + say + " || { cat " + say + "; exit 1; }"
	r, _ := runFlow(t, e, fl, map[string]any{"delta": 1})
	wantSucceeded(t, r)
	_, err := e.Promote(t.Context(), r.ID, 1)
	must(t, err)
	for text, want := range map[string]string{"": "its seed can't be verified: verify exited 1 and printed nothing", "too small\n": "verify exited 1: too small"} {
		must(t, os.WriteFile(say, []byte(text), 0600))
		if err := e.Rollback(t.Context(), pa.Experiment, "seed"); err == nil || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestReplayRejectsInflatedScore(t *testing.T) {
	e, fl, _ := experimentFixture(t)
	pa := fl.Step("attempt").Parallel
	pa.MeasureSeed = true
	pa.Score = "if test -f ../.git; then echo 500; else cat value; fi"
	r, _ := runFlow(t, e, fl, map[string]any{"delta": -3})
	wantSucceeded(t, r)
	if _, err := e.Promote(t.Context(), r.ID, 1); err == nil || !strings.Contains(err.Error(), "does not improve") {
		t.Fatalf("promotion: %v", err)
	}
	rows, err := e.Store.RunCandidates(t.Context(), r.ID)
	must(t, err)
	if *rows[0].Score != 500 || *rows[0].VerifiedScore != 7 || rows[0].PromotedAt != "" {
		t.Fatal(rows)
	}
}
