package store

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/event"
)

func TestClaimForTickets(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "mola.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Payloads that name no ticket, or aren't even an object, match none.
	if _, err := s.db.Exec(`INSERT INTO inbox(flow,event_id,payload) VALUES('f','bad','{'),('f','marker','"[REDACTED]"')`); err != nil {
		t.Fatal(err)
	}
	if err := s.Enqueue(ctx, "f", "", "", []event.Event{{ID: "none"}, {ID: "a@1", Data: map[string]any{"issue": "a"}}, {ID: "b@1", Data: map[string]any{"issue": "b"}}}); err != nil {
		t.Fatal(err)
	}
	if c, err := s.Claim(ctx, "f", "c"); err != nil || c != nil {
		t.Fatal(c, err)
	}
	c, err := s.Claim(ctx, "f", "c", "b")
	if err != nil || c == nil || c.Event.ID != "b@1" {
		t.Fatal(c, err)
	}
	if d, err := s.Working(ctx, "f"); err != nil || d == nil || d.EventID != "b@1" {
		t.Fatal(d, err)
	}
	// Its worker died: the flow isn't busy, and the ticket can be claimed again.
	if _, err := s.db.Exec("UPDATE inbox SET deadline=1 WHERE event_id='b@1'"); err != nil {
		t.Fatal(err)
	}
	if d, err := s.Working(ctx, "f"); err != nil || d != nil {
		t.Fatal(d, err)
	}
	if c, err := s.Claim(ctx, "f", "b"); err != nil || c == nil || c.Event.ID != "b@1" {
		t.Fatal(c, err)
	}
}

func TestWorked(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "mola.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for id, event := range map[string]string{"r1": `{"issue":"a"}`, "r2": `{"issue":"a"}`, "r3": "marker", "r4": `{"issue":"other"}`} {
		if err := s.CreateRun(ctx, &Run{ID: id, Flow: "f", Event: event, Status: StatusFailed, StartedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateRun(ctx, &Run{ID: "judge", Flow: "council", Event: `{"issue":"b"}`, Status: StatusSucceeded, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	ask := func(want ...string) {
		t.Helper()
		got, err := s.Worked(ctx, []string{"a", "b", "c"}, "council")
		slices.Sort(got)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%q %v, want %q", got, err, want)
		}
	}
	if err := s.Enqueue(ctx, "f", "", "", []event.Event{{ID: "c@1", Data: map[string]any{"issue": "c"}}}); err != nil {
		t.Fatal(err)
	}
	ask("a") // c is only queued
	if _, err := s.Claim(ctx, "f"); err != nil {
		t.Fatal(err)
	}
	ask("a", "c")
}

// A run is interrupted once its lease has passed, also if nothing has polled
// its flow since, and the operator can then end it.
func TestInterrupted(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "mola.db"))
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
	is := func(run string, delivery int64, want bool) {
		t.Helper()
		if d, yes, err := s.Interrupted(ctx, run); err != nil || d != delivery || yes != want {
			t.Errorf("%s: %d %v %v", run, d, yes, err)
		}
	}
	check(s.Enqueue(ctx, "f", "", "", []event.Event{{ID: "a@1"}}))
	c, err := s.Claim(ctx, "f")
	check(err)
	check(s.StartRun(ctx, &Run{ID: "r1", Flow: "f", EventID: "a@1", Status: StatusRunning, StartedAt: time.Now()}, c.Token))
	is("r1", 1, false)
	if err := s.Resolve(ctx, 1, "ack"); err == nil {
		t.Error("a run with a live worker was given up")
	}
	_, err = s.db.Exec("UPDATE inbox SET deadline=1")
	check(err)
	is("r1", 1, true)
	check(s.Resolve(ctx, 1, "ack"))
	is("r1", 0, false)
	if r, err := s.LookupRun(ctx, "r1"); err != nil || r.Status != StatusFailed {
		t.Error(r, err)
	}

	check(s.CreateRun(ctx, &Run{ID: "new", Flow: "f", Status: StatusRunning, StartedAt: time.Now()}))
	check(s.CreateRun(ctx, &Run{ID: "old", Flow: "f", Status: StatusRunning, StartedAt: time.Now().Add(-time.Hour)}))
	is("new", 0, false)
	is("old", 0, true)
	check(s.StartStep(ctx, "old", 1, "s", "shell", 1, time.Now()))
	is("old", 0, false)
	is("none", 0, false)
}
