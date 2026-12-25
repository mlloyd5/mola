package store

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/event"
)

func TestFailures(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	base := time.Now().Add(-time.Hour)
	n := 0
	add := func(id, flow, eventID, data, status, msg string) {
		t.Helper()
		n++
		r := &Run{ID: id, Flow: flow, EventID: eventID, Event: data, Status: StatusRunning, StartedAt: base.Add(time.Duration(n) * time.Second)}
		check(s.CreateRun(ctx, r))
		if status != StatusRunning {
			fin := r.StartedAt.Add(time.Millisecond)
			r.Status, r.Error, r.FinishedAt = status, msg, &fin
			check(s.FinishRun(ctx, r))
		}
	}
	add("plain", "f", "a", `{}`, StatusFailed, "x")
	add("limit", "f", "b", `"[REDACTED]"`, StatusLimit, "x")
	add("plateau", "f", "c", `{}`, StatusPlateau, "")
	add("retried", "f", "d", `{}`, StatusFailed, "x")
	add("retry", "f", "d", `{}`, StatusSucceeded, "")
	add("nightly", "f", "cron:1", `{}`, StatusFailed, "x")
	add("next-night", "f", "cron:2", `{}`, StatusRunning, "")
	add("edited", "f", "t-1@1", `{"issue":"t-1"}`, StatusFailed, "x")
	add("edited-ok", "f", "t-1@2", `{"issue":"t-1"}`, StatusSucceeded, "")
	add("other-ticket", "f", "t-2@1", `{"issue":"t-2"}`, StatusFailed, "x")
	add("other-flow", "g", "d", `{}`, StatusFailed, "x")
	add("operator", "f", "e", `{}`, StatusFailed, reconciled)
	add("dismissed", "f", "g", `{}`, StatusFailed, "x")
	check(s.Dismiss(ctx, DismissRun, "dismissed"))
	check(s.Dismiss(ctx, DismissRun, "dismissed"))
	ids := func(since time.Time) []string {
		t.Helper()
		runs, err := s.Failures(ctx, since, 10, nil)
		check(err)
		var out []string
		for _, r := range runs {
			out = append(out, r.ID)
		}
		return out
	}
	if got, want := ids(base), []string{"other-flow", "other-ticket", "limit", "plain"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// Skipped runs don't use up the limit.
	runs, err := s.Failures(ctx, base, 2, func(r Run) bool { return r.Flow == "g" })
	if check(err); len(runs) != 2 || runs[0].ID != "other-ticket" || runs[1].ID != "limit" {
		t.Fatal("with g skipped:", runs)
	}
	if got := ids(time.Now()); len(got) != 0 {
		t.Fatal("old failures listed", got)
	}
}

func TestReleaseClaim(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	evs := []event.Event{{ID: "a"}}
	if err := s.Enqueue(ctx, "f", "", "", evs); err != nil {
		t.Fatal(err)
	}
	c, err := s.Claim(ctx, "f")
	if err != nil || c == nil {
		t.Fatal(c, err)
	}
	if err := s.Release(ctx, c, true); err != nil {
		t.Fatal(err)
	}
	if s.Release(ctx, c, false) == nil {
		t.Fatal("released a claim twice")
	}
	if d, err := s.Delivery(ctx, "f", "a"); d != nil || err != nil {
		t.Fatal("dropped delivery remains", d, err)
	}
	if err := s.Enqueue(ctx, "f", "", "", evs); err != nil {
		t.Fatal(err)
	}
	if d, err := s.Delivery(ctx, "f", "a"); err != nil || d == nil || d.State != "queued" {
		t.Fatal("dropped event was not offered again", d, err)
	}
}
