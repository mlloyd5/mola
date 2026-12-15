package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Both workers finish verification using the same original parent. Only
// the first SQLite commit may advance the experiment.
func TestAcceptStaleSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	ctx := t.Context()
	open := func() *Store {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	first, second := open(), open()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := first.OpenExperiment(ctx, Experiment{Name: "test", Flow: "f", Step: "s", Repo: "repo", Base: "base"})
	check(err)
	makeAttempt := func(db *Store, id string) Candidate {
		t.Helper()
		x, err := db.Experiment(ctx, "test")
		check(err)
		score := 2.0
		r := &Run{ID: id, Flow: "f", Status: StatusSucceeded, StartedAt: time.Now()}
		check(db.CreateRun(ctx, r))
		check(db.AddStep(ctx, &StepRecord{RunID: id, Seq: 1, Step: "s", Status: "ok"}, Candidate{Winner: true, Experiment: x.Name, Parent: x.Accepted, Score: &score, Patch: "patch", PatchSHA256: "digest"}))
		cs, err := db.RunCandidates(ctx, id)
		check(err)
		return cs[0]
	}
	a, b := makeAttempt(first, "a"), makeAttempt(second, "b")
	check(first.Accept(ctx, a))
	if err := second.Accept(ctx, b); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("second promotion: %v", err)
	}
	x, err := second.Experiment(ctx, "test")
	check(err)
	if x.Accepted != a.Attempt {
		t.Fatalf("baseline moved: %+v", x)
	}
	cs, err := first.RunCandidates(ctx, "b")
	check(err)
	if cs[0].PromotedAt != "" {
		t.Fatal("stale attempt marked promoted")
	}
}
