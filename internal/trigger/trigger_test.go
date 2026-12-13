package trigger

import (
	"context"
	"testing"
	"time"

	"github.com/robfig/cron/v3"
)

func TestCronFiresOncePerSchedule(t *testing.T) {
	sched, _ := cron.ParseStandard("0 17 * * *")
	now := time.Date(2026, 12, 12, 16, 0, 0, 0, time.UTC)
	c := &Cron{Schedule: sched, Now: func() time.Time { return now }}
	ctx := context.Background()

	evs, cur, _ := c.Poll(ctx, "")
	if len(evs) != 0 {
		t.Fatal("first poll should only set a baseline")
	}
	evs, cur, _ = c.Poll(ctx, cur)
	if len(evs) != 0 {
		t.Fatal("not due yet")
	}
	now = now.Add(90 * time.Minute) // 17:30
	evs, cur, _ = c.Poll(ctx, cur)
	if len(evs) != 1 || evs[0].ID != "cron:2026-12-12T17:00:00Z" {
		t.Fatalf("want one 17:00 event, got %+v", evs)
	}
	evs, cur, _ = c.Poll(ctx, cur)
	if len(evs) != 0 {
		t.Fatal("should not refire")
	}
	now = now.Add(72 * time.Hour) // missed three days: one event for the latest
	evs, _, _ = c.Poll(ctx, cur)
	if len(evs) != 1 || evs[0].ID != "cron:2026-12-15T17:00:00Z" {
		t.Fatalf("want one catch-up event, got %+v", evs)
	}
}

func TestScriptTrigger(t *testing.T) {
	s := &Script{Command: `echo '{"id":"a","x":1}'; echo '{"x":2}'; echo "{\"_cursor\":\"c-$MOLA_CURSOR\"}"`, Dir: t.TempDir()}
	evs, cur, err := s.Poll(context.Background(), "0")
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 || evs[0].ID != "a" || evs[1].ID[:7] != "sha256:" || cur != "c-0" {
		t.Fatalf("evs=%+v cur=%q", evs, cur)
	}
}
