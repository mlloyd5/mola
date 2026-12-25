package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestLiveActivityAcrossConnections(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "mola.db")
	open := func() *Store {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	worker, viewer := open(), open()
	now := time.Now()
	r := &Run{ID: "one", Flow: "review", StartedAt: now, Status: StatusRunning}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	read := func(want string) Activity {
		t.Helper()
		rows, err := viewer.Active(ctx)
		check(err)
		if len(rows) != 1 || rows[0].State != want {
			t.Fatalf("wanted %s: %+v", want, rows)
		}
		return rows[0]
	}
	check(worker.CreateRun(ctx, r))
	read("unverified")
	check(worker.StartStep(ctx, r.ID, 1, "review", "prompt", 1, now.Add(-time.Minute)))
	read("stale")
	_, err := worker.Heartbeat(ctx, r.ID)
	check(err)
	read("running")
	check(worker.AddStep(ctx, &StepRecord{RunID: r.ID, Seq: 1, Step: "review", Kind: "prompt", CostUSD: 0.25}))
	read("finishing")
	check(worker.StartStep(ctx, r.ID, 2, "review", "prompt", 2, now))
	if a := read("running"); a.Step != "review" || a.Seq != 2 || a.Visit != 2 || a.Completed != 1 || a.CostUSD != 0.25 {
		t.Fatalf("activity: %+v", a)
	}
	check(viewer.RequestStop(ctx, r.ID))
	if a := read("stopping"); time.Since(a.Heartbeat) > time.Minute {
		t.Fatal("no heartbeat", a.Heartbeat)
	}
	r.Status, r.FinishedAt = StatusFailed, &now
	check(worker.FinishRun(ctx, r))
	rows, err := viewer.Active(ctx)
	check(err)
	if len(rows) != 0 {
		t.Fatal(rows)
	}
	var count int
	check(viewer.db.QueryRow("SELECT count(*) FROM run_activity").Scan(&count))
	if count != 0 {
		t.Fatal("finished activity leaked")
	}
}
