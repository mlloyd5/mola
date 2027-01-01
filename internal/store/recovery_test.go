package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestReconcileAndAtomicSettlement(t *testing.T) {
	ctx := t.Context()
	db, err := Open(filepath.Join(t.TempDir(), "db"))
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(err)
	defer db.Close()
	old, stamp := time.Now().Add(-2*time.Minute), time.Now()
	r := &Run{ID: "r", Flow: "f", StartedAt: old, Status: StatusRunning}
	check(db.CreateRun(ctx, r))
	check(db.StartStep(ctx, r.ID, 1, "s", "prompt", 1, stamp))
	if err = db.ReconcileManual(ctx, "r"); err == nil {
		t.Fatal("live run reclaimed")
	}
	check(db.StartInvocation(ctx, Invocation{RunID: "r", Seq: 1}))
	pull, err := db.RecordPull(ctx, ArmPull{RunID: "r", Pool: "p", Arm: "a"})
	check(err)
	r.Status, r.FinishedAt = StatusSucceeded, &stamp
	if err = db.Finalize(ctx, r, map[int64]float64{pull: 1, 999: 1}, false, nil); err == nil {
		t.Fatal("unknown pull settlement")
	}
	stored, err := db.LookupRun(ctx, "r")
	check(err)
	ps, err := db.RunPulls(ctx, "r")
	check(err)
	if ps[0].Reward != nil || stored.Status != StatusRunning {
		t.Fatal("partial finalization")
	}
	check(db.StartStep(ctx, r.ID, 1, "s", "prompt", 1, old))
	check(db.ReconcileManual(ctx, "r"))
	if err = db.StartStep(ctx, "r", 2, "s", "prompt", 2, stamp); err == nil {
		t.Fatal("reconciled run resumed")
	}
	if err = db.StartInvocation(ctx, Invocation{RunID: "r", Seq: 2}); err == nil {
		t.Fatal("late invocation")
	}
	calls, err := db.Invocations(ctx, "r")
	check(err)
	if calls[0].Outcome != "interrupted" || calls[0].Known {
		t.Fatal(calls)
	}
}
