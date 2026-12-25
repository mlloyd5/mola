package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/secret"
)

func TestQuarantinePreservesProgress(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Secrets = secret.New([]string{`APP_CREDENTIALS={"z":"fictional-canary", "a":1}`}, nil)
	bad := event.Event{ID: "sensitive", Data: map[string]any{"a": 1, "z": "fictional-canary"}}
	if err := s.Enqueue(ctx, "f", "", "1", []event.Event{bad, {ID: "legacy"}, {ID: "corrupt"}, {ID: "next"}}); err != nil {
		t.Fatal(err)
	}
	var payload, state string
	if err := s.db.QueryRow("SELECT payload,state FROM inbox WHERE event_id='sensitive'").Scan(&payload, &state); err != nil || state != "quarantined" || payload != "{}" {
		t.Fatalf("unsafe delivery: %q %q %v", payload, state, err)
	}
	for id, value := range map[string]string{"legacy": `"[REDACTED:env APP_CREDENTIALS]"`, "corrupt": `{"truncated":`} {
		if _, err := s.db.Exec("UPDATE inbox SET payload=? WHERE event_id=?", value, id); err != nil {
			t.Fatal(err)
		}
	}
	c, err := s.Claim(ctx, "f")
	if err != nil || c == nil || c.Event.ID != "next" || c.Event.Data == nil {
		t.Fatalf("valid delivery blocked: %+v %v", c, err)
	}
	items, err := s.Inbox(ctx)
	if err != nil || len(items) != 4 {
		t.Fatalf("pending: %+v %v", items, err)
	}
	for _, item := range items[:3] {
		if item.State != "quarantined" || s.Resolve(ctx, item.ID, "retry") == nil {
			t.Fatalf("unsafe retry: %+v", item)
		}
		if err := s.Resolve(ctx, item.ID, "ack"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Enqueue(ctx, "f", "1", "2", []event.Event{bad}); err != nil {
		t.Fatal(err)
	}
	if pending, err := s.Inbox(ctx); err != nil || len(pending) != 1 || pending[0].EventID != "next" {
		t.Fatal("lost deduplication", pending, err)
	}
}

func TestQuarantineAfterRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ev := event.Event{ID: "old", Data: map[string]any{"opaque": "fictional-canary"}}
	if err := s.Enqueue(ctx, "f", "", "cursor", []event.Event{ev}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Secrets = secret.New([]string{`APP_CREDENTIALS={"opaque":"fictional-canary"}`}, nil)
	if c, err := s.Claim(ctx, "f"); c != nil || err != nil {
		t.Fatal("replayed old credential", c, err)
	}
	if pending, err := s.Inbox(ctx); err != nil || len(pending) != 1 || pending[0].State != "quarantined" {
		t.Fatal("quarantine was not committed without a successor", pending, err)
	}
	if cur, err := s.Cursor(ctx, "f"); err != nil || cur != "cursor" {
		t.Fatal(cur, err)
	}
}

func TestInboxAtomicAndFenced(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "db")
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	a, err := Open(path)
	check(err)
	defer a.Close()
	b, err := Open(path)
	check(err)
	defer b.Close()
	ev := event.Event{ID: "x", Data: map[string]any{"task": "a"}}
	if err = a.Enqueue(ctx, "f", "", "bad", []event.Event{ev, {}}); err == nil {
		t.Fatal("invalid batch accepted")
	}
	cur, err := b.Cursor(ctx, "f")
	check(err)
	if cur != "" {
		t.Fatal(cur)
	}
	check(b.Enqueue(ctx, "f", "", "1", []event.Event{ev, ev, {ID: "y"}}))
	if err = a.Enqueue(ctx, "f", "", "2", nil); err == nil {
		t.Fatal("stale cursor")
	}
	type result struct {
		c   *Claim
		err error
	}
	ch := make(chan result, 2)
	for _, s := range []*Store{a, b} {
		go func() { c, err := s.Claim(ctx, "f"); ch <- result{c, err} }()
	}
	var claim *Claim
	for range 2 {
		r := <-ch
		check(r.err)
		if r.c != nil {
			if claim != nil {
				t.Fatal("two claims")
			}
			claim = r.c
		}
	}
	if claim == nil || claim.Event.ID != "x" || claim.Event.Data["task"] != "a" {
		t.Fatal(claim)
	}
	expire := func() { _, err := a.db.Exec("UPDATE inbox SET deadline=0"); check(err) }
	expire()
	c, err := b.Claim(ctx, "f")
	check(err)
	r := &Run{ID: "run", Flow: "f", EventID: "x", Status: StatusRunning, StartedAt: time.Now()}
	if err = a.StartRun(ctx, r, claim.Token); err == nil {
		t.Fatal("expired claim started")
	}
	check(b.StartRun(ctx, r, c.Token))
	expire()
	_, err = b.Heartbeat(ctx, r.ID)
	check(err)
	active, err := a.Claim(ctx, "f")
	check(err)
	if active != nil {
		t.Fatal("active lease lost")
	}
	expire()
	next, err := a.Claim(ctx, "f")
	check(err)
	if next.Event.ID != "y" {
		t.Fatal("replayed ambiguous task")
	}
	pending, err := a.Inbox(ctx)
	check(err)
	if len(pending) != 2 || pending[0].State != "review" {
		t.Fatal(pending)
	}
	check(a.Resolve(ctx, pending[0].ID, "retry"))
	r.Status = StatusSucceeded
	r.FinishedAt = &r.StartedAt
	if err = b.FinishRun(ctx, r); err == nil {
		t.Fatal("old worker settled after reconciliation")
	}
	if err = a.Resolve(ctx, pending[0].ID, "ack"); err == nil {
		t.Fatal("double resolution")
	}
}
func TestClaimRetryLimit(t *testing.T) {
	ctx := t.Context()
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Enqueue(ctx, "f", "", "", []event.Event{{ID: "x"}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		c, err := s.Claim(ctx, "f")
		if err != nil || (c == nil) != (i == 3) {
			t.Fatalf("%d %+v %v", i, c, err)
		}
		if _, err = s.db.Exec("UPDATE inbox SET deadline=0"); err != nil {
			t.Fatal(err)
		}
	}
	items, err := s.Inbox(ctx)
	if err != nil || len(items) != 1 || items[0].State != "review" || items[0].Attempts != 3 {
		t.Fatal(items, err)
	}
	if err = s.Resolve(ctx, items[0].ID, "ack"); err != nil {
		t.Fatal(err)
	}
}
