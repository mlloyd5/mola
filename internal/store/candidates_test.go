package store

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestCandidateAtomicityAndReopen(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	run := &Run{ID: "run1", StartedAt: time.Now(), Status: StatusRunning}
	if err := db.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	step := &StepRecord{RunID: run.ID, Seq: 1, Step: "answers", Kind: "parallel"}
	c := Candidate{Index: 0, Output: "ok", CostUSD: 0.25, Model: "test", Winner: true,
		Repos:   []RepoCheckout{{Name: "lib", Backend: "git", Repo: "/src/lib", Worktree: "/w/a-0.lib", Branch: "mola/run1/a-0.lib", Base: "abc", Head: "abc", State: "clean", Filters: map[string]string{}}},
		Filters: map[string]string{"filter.x.clean": "abc"}}
	if err := db.AddStep(ctx, step, c, c); err == nil {
		t.Fatal("duplicate branch index accepted")
	}
	// The same sequence must still be available after rollback.
	if err := db.AddStep(ctx, step, c); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cs, err := db.RunCandidates(ctx, run.ID)
	c.RunID, c.Seq, c.Step = run.ID, step.Seq, step.Step
	if err != nil || len(cs) != 1 || !reflect.DeepEqual(cs[0], c) {
		t.Fatalf("reopened candidates: %+v, %v", cs, err)
	}
}
