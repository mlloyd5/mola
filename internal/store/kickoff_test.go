package store

import (
	"path/filepath"
	"testing"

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
