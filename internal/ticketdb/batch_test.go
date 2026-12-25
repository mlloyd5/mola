package ticketdb

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/ticket"
)

func TestBatch(t *testing.T) {
	ctx, s := t.Context(), openTest(t)
	old := mustCreate(t, s, Operator, New{Title: "old", Labels: []string{"x"}})
	var made Ticket
	err := s.Batch(ctx, Operator, map[string]any{"plan": "p"}, func(b *Batch) error {
		var err error
		if made, err = b.Create(ctx, New{Title: "new", Labels: []string{"g"}, Links: []Link{{Parent, old.ID}}}); err != nil {
			return err
		}
		b.Edit(ctx, old.ID, Edit{Title: ptr("older")})
		b.AddLabel(ctx, old.ID, "x") // has it
		b.AddLabel(ctx, old.ID, "g")
		b.RemoveLabel(ctx, old.ID, "x")
		b.Link(ctx, made.ID, WaitsFor, old.ID)
		b.Unlink(ctx, made.ID, WaitsFor, old.ID)
		if err := b.Note(ctx, old.ID, "hello"); err != nil {
			return err
		}
		got, err := b.Labelled(ctx, "g")
		if len(got) != 2 || got[0].ID != old.ID || got[1].ID != made.ID {
			t.Errorf("the batch doesn't see its own changes: %+v", got)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	events, err := s.Events(ctx, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for i, e := range events {
		kinds = append(kinds, e.Kind)
		if e.Revision != int64(i+1) {
			t.Errorf("event %d has revision %d", i+1, e.Revision)
		}
		if i > 0 && !strings.Contains(string(e.Data), `"plan":"p"`) {
			t.Errorf("%s isn't marked: %s", e.Kind, e.Data)
		}
	}
	// Adding a label it has moves nothing.
	if want := []string{"create", "edit", "label", "unlabel", "note"}; !slices.Equal(kinds, want) {
		t.Errorf("events %v, want %v", kinds, want)
	}
	if got, _ := s.Get(ctx, old.ID); got.Revision != 5 || got.Title != "older" {
		t.Errorf("%+v", got)
	}
}

func TestBatchWritesAllOrNothing(t *testing.T) {
	ctx, s := t.Context(), openTest(t)
	a := mustCreate(t, s, Operator, New{Title: "a"})
	b := mustCreate(t, s, Operator, New{Title: "b", Links: []Link{{WaitsFor, a.ID}}})
	before := snapshot(t, s)
	token := "ghp_" + strings.Repeat("a1B2", 9)
	for name, fn := range map[string]func(*Batch) error{
		"cycle":           func(x *Batch) error { return x.Link(ctx, a.ID, WaitsFor, b.ID) },
		"self link":       func(x *Batch) error { return x.Link(ctx, a.ID, WaitsFor, a.ID) },
		"link kind":       func(x *Batch) error { return x.Link(ctx, a.ID, "nope", b.ID) },
		"no such ticket":  func(x *Batch) error { return x.Note(ctx, "mo-none", "x") },
		"secret":          func(x *Batch) error { return x.Note(ctx, a.ID, token) },
		"secret title":    func(x *Batch) error { _, err := x.Create(ctx, New{Title: token}); return err },
		"empty label":     func(x *Batch) error { return x.AddLabel(ctx, a.ID, "") },
		"empty note":      func(x *Batch) error { return x.Note(ctx, a.ID, "") },
		"the caller":      func(*Batch) error { return errors.New("no") },
		"ignored failure": func(x *Batch) error { x.Edit(ctx, a.ID, Edit{Title: ptr("")}); return nil },
		"after a failure": func(x *Batch) error { x.Note(ctx, "mo-none", "x"); return x.Note(ctx, a.ID, "x") },
	} {
		err := s.Batch(ctx, Operator, nil, func(b *Batch) error {
			if err := b.Edit(ctx, a.ID, Edit{Title: ptr("changed")}); err != nil {
				t.Fatal(err)
			}
			return fn(b)
		})
		if err == nil || strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "\n") {
			t.Errorf("%s: %v", name, err)
		}
		if snapshot(t, s) != before {
			t.Fatalf("%s wrote something", name)
		}
	}
	if err := s.Batch(ctx, run1, nil, func(*Batch) error { return nil }); err == nil {
		t.Error("a run may not change several tickets at once")
	}
}

func TestLabelledSaysWhatWasClaimed(t *testing.T) {
	ctx, s := t.Context(), openTest(t)
	a := mustCreate(t, s, Operator, New{Title: "a", Labels: []string{"g"}})
	b := mustCreate(t, s, Operator, New{Title: "b", Labels: []string{"g", "approved"}})
	mustCreate(t, s, Operator, New{Title: "c", Labels: []string{"gg"}})
	b, err := s.Claim(ctx, run1, b.ID, rev(b))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Release(ctx, Operator, b.ID, ticket.Guard{}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Labelled(ctx, "g")
	if err != nil || len(got) != 2 || got[0].ID != a.ID || got[0].Claimed || got[1].ID != b.ID || !got[1].Claimed {
		t.Errorf("%+v %v", got, err)
	}
}

// openStaged routes tickets by their stage.
func openStaged(t *testing.T) *Store {
	t.Helper()
	o := options()
	o.Decide = func(_ context.Context, tk ticket.Ticket) (ticket.Decision, error) {
		if s := tk.Label("stage:"); s != "" {
			return ticket.Decision{State: ticket.Unapproved, Flow: s + "-flow"}, nil
		}
		return ticket.Decision{State: ticket.Routed, Flow: "first"}, nil
	}
	s, err := Open(filepath.Join(t.TempDir(), "tickets.db"), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestAdvance(t *testing.T) {
	ctx, s := t.Context(), openStaged(t)
	tk := mustCreate(t, s, Operator, New{Title: "a", Labels: approved})
	tk, err := s.Claim(ctx, run1, tk.ID, rev(tk))
	if err != nil {
		t.Fatal(err)
	}
	guard := ticket.Guard{Revision: rev(tk)}
	before := snapshot(t, s)
	for name, try := range map[string]func() (Ticket, error){
		"a run": func() (Ticket, error) { return s.Advance(ctx, run1, tk.ID, guard, "", "build", "") },
		"old revision": func() (Ticket, error) {
			return s.Advance(ctx, Operator, tk.ID, ticket.Guard{Revision: "1"}, "", "build", "")
		},
		"other stage":   func() (Ticket, error) { return s.Advance(ctx, Operator, tk.ID, guard, "build", "review", "") },
		"another route": func() (Ticket, error) { return s.Advance(ctx, Operator, tk.ID, guard, "", "build", "first") },
	} {
		if _, err := try(); err == nil {
			t.Errorf("%s: no error", name)
		}
		if snapshot(t, s) != before {
			t.Fatalf("%s wrote something", name)
		}
	}

	got, err := s.Advance(ctx, Operator, tk.ID, guard, "", "build", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusOpen || got.Assignee != "" || !slices.Equal(got.Labels, []string{"stage:build"}) || got.Revision != tk.Revision+1 {
		t.Errorf("%+v", got)
	}
	events, err := s.Events(ctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	last := events[len(events)-1]
	if want := `{"approval_removed":true,"from":"mola:r1","stage_from":"","stage_to":"build"}`; last.Kind != "release" || string(last.Data) != want {
		t.Errorf("%s %s", last.Kind, last.Data)
	}
	if _, err := s.Advance(ctx, Operator, tk.ID, ticket.Guard{}, "build", "review", ""); err == nil || !strings.Contains(err.Error(), "not held by a run") {
		t.Errorf("an open ticket advanced: %v", err)
	}
}

func TestAdvanceApproves(t *testing.T) {
	ctx, s := t.Context(), openStaged(t)
	tk := mustCreate(t, s, Operator, New{Title: "a", Labels: []string{"approved", "stage:build"}})
	tk, err := s.Claim(ctx, run1, tk.ID, rev(tk))
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Advance(ctx, Operator, tk.ID, ticket.Guard{Revision: rev(tk)}, "build", "review", "review-flow")
	if err != nil {
		t.Fatal(err)
	}
	if got.ApprovedFlow != "review-flow" || !slices.Equal(got.Labels, []string{"approved", "stage:review"}) {
		t.Errorf("%+v", got)
	}
}
