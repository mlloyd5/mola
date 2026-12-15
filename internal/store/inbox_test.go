package store

import (
	"github.com/mlloyd5/mola/internal/event"
	"path/filepath"
	"testing"
	"time"
)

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
	check(b.Heartbeat(ctx, r.ID))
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
