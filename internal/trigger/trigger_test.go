package trigger

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/mlloyd5/mola/internal/config"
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

func TestCheck(t *testing.T) {
	for _, c := range []struct {
		trigger config.Trigger
		want    string // "" if it is fine
	}{
		{config.Trigger{Type: "manual"}, ""},
		{config.Trigger{Type: "ticket"}, ""},
		{config.Trigger{Type: "cron", Schedule: "0 3 * * *"}, ""},
		{config.Trigger{Type: "cron", Schedule: "0 0 29 2 *"}, ""},
		{config.Trigger{Type: "cron", Schedule: "TZ=UTC @daily"}, ""},
		{config.Trigger{Type: "cron", Schedule: "61 * * * *"}, "61 * * * *"},
		{config.Trigger{Type: "cron", Schedule: "0 3 * *"}, "expected exactly 5 fields"},
		{config.Trigger{Type: "cron", Schedule: "TZ=UTC"}, "no fields after the time zone"},
		{config.Trigger{Type: "cron", Schedule: "0 0 30 2 *"}, "no such day"},
		{config.Trigger{Type: "github_pr", Repos: []string{"o/r", "my-org/x.y_z"}}, ""},
		{config.Trigger{Type: "github_pr", Repos: []string{"o/r"}, State: "all"}, ""},
		{config.Trigger{Type: "github_pr", Repos: []string{"o/r"}, State: "opened"}, "open, closed, merged or all"},
		{config.Trigger{Type: "github_pr", Repos: []string{"o/r", "r"}}, `"r" must have the form owner/name`},
		{config.Trigger{Type: "github_pr", Repos: []string{"https://github.com/o/r"}}, "owner/name"},
	} {
		if err := Check(c.trigger); (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v", c.trigger, err)
		}
	}
}

// It used to look for the next time for ever.
func TestCronThatNeverComes(t *testing.T) {
	p, err := New(config.Trigger{Type: "cron", Schedule: "0 0 30 2 *"}, "", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if evs, _, err := p.Poll(t.Context(), "2026-01-01T00:00:00Z"); err != nil || len(evs) != 0 {
		t.Fatal(evs, err)
	}
}

// jq prints null when there is nothing to report.
func TestScriptTriggerNull(t *testing.T) {
	for out, want := range map[string]int{"null": 0, "[null]": 0, `null {"id":"a"} null`: 1, `[null,{"id":"a"}]`: 1, "{}": 1} {
		s := &Script{Command: "echo '" + out + "'", Dir: t.TempDir()}
		evs, cur, err := s.Poll(context.Background(), "7")
		if err != nil || len(evs) != want || cur != "7" {
			t.Errorf("%s: %+v, cursor %q, %v", out, evs, cur, err)
		}
	}
}

// A script compares its cursor, and MOLA_CURSOR=1.766666666e+09 is no number
// to a shell.
func TestScriptTriggerCursor(t *testing.T) {
	for printed, want := range map[string]string{`1766666666`: "1766666666", `1766666666123456789`: "1766666666123456789", `"a\"b"`: `a"b`, `""`: ""} {
		s := &Script{Command: "cat <<'EOF'\n{\"id\": 12345678}\n{\"_cursor\": " + printed + "}\nEOF", Dir: t.TempDir()}
		evs, cur, err := s.Poll(context.Background(), "7")
		// The ID stays as it was, or old events would count as new.
		if err != nil || cur != want || len(evs) != 1 || evs[0].ID != "1.2345678e+07" || evs[0].Data["id"] != 12345678.0 {
			t.Errorf("%s: %+v, cursor %q, %v", printed, evs, cur, err)
		}
	}
}
