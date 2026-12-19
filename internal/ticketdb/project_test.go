package ticketdb

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/ticket"
)

func loadProject(t *testing.T, yaml string) *config.Project {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mola.yaml"), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSourceForBeads(t *testing.T) {
	p := loadProject(t, "tickets: {source: beads}\n")
	src, err := SourceFor(p)
	if err != nil || src != (ticket.Beads{Dir: p.Dir}) {
		t.Fatal(src, err)
	}
}

// The native source reads a project with no tickets.db as empty and never
// creates it, and finds the file once the first ticket makes it.
func TestSourceForNativeBeforeFirstTicket(t *testing.T) {
	ctx := t.Context()
	p := loadProject(t, "tickets: {prefix: mo}\n")
	src, err := SourceFor(p)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if ts, err := src.Ready(ctx); err != nil || ts != nil {
		t.Fatal("ready:", ts, err)
	}
	if ts, err := src.List(ctx, StatusOpen); err != nil || ts != nil {
		t.Fatal("list:", ts, err)
	}
	if _, err := src.Show(ctx, "mo-1"); err == nil || !strings.Contains(err.Error(), "no tickets yet") {
		t.Fatal("show:", err)
	}
	if err := src.AddLabel(ctx, "mo-1", "approved", ticket.Guard{}); err == nil || !strings.Contains(err.Error(), "no tickets yet") {
		t.Fatal("label:", err)
	}
	if _, err := os.Stat(p.Settings.StateDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("reading created state:", err)
	}

	s, err := Open(Path(p), OptionsFor(p))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a := mustCreate(t, s, Operator, New{Title: "a"})
	ready, err := src.Ready(ctx)
	if err != nil || len(ready) != 1 || src.EventID(ready[0]) != a.ID+"@1" || !strings.HasPrefix(a.ID, "mo-") {
		t.Fatal("the first ticket was not seen:", ready, err)
	}
	if err := src.AddLabel(ctx, a.ID, "approved", ticket.Guard{Revision: "1"}); err != nil {
		t.Fatal(err)
	}
}

// racing changes the ticket between Approve's check and its write.
type racing struct {
	ticket.Source
	meanwhile func()
}

func (r racing) AddLabel(ctx context.Context, id, label string, g ticket.Guard) error {
	r.meanwhile()
	return r.Source.AddLabel(ctx, id, label, g)
}

// A label change while the operator approves wins: unlike Beads, the
// approval is guarded by the revision the operator saw.
func TestApprovalLosesRaceWithLabel(t *testing.T) {
	ctx := t.Context()
	p := loadProject(t, "tickets: {source: native}\n")
	p.Routes = []config.Route{{Match: &config.Match{}, Flow: "fix"}}
	src, err := SourceFor(p)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	s, err := Open(Path(p), OptionsFor(p))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a := mustCreate(t, s, Operator, New{Title: "a"})
	seen, err := src.Show(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := racing{src, func() {
		if _, err := s.AddLabel(ctx, Operator, a.ID, "urgent", ticket.Guard{}); err != nil {
			t.Fatal(err)
		}
	}}
	if err := ticket.Approve(ctx, r, p, seen, ticket.Decide(p, seen, true)); !errors.Is(err, ticket.ErrChanged) {
		t.Fatal("approval won the race:", err)
	}
	if got, _ := s.Get(ctx, a.ID); slices.Contains(got.Labels, "approved") {
		t.Fatal("approved anyway:", got.Labels)
	}
}
