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

// A project whose tickets may still be in Beads is refused until the import
// fills tickets.db, or until mola.yaml says to start without them. bd finds a
// .beads/ in a parent directory, so the check looks up to the top of the Git
// checkout, and no further.
func TestSourceForTicketsLeftInBeads(t *testing.T) {
	for _, c := range []struct {
		name        string
		yaml        string // "" for no mola.yaml
		beads, git  string // where: "svc" (the project), "repo" (its parent) or "top" (above that); "" for none
		store       string // "", "empty" or "ticket"
		wantRefused bool
	}{
		{"beads in project", "agents: {}\n", "svc", "", "", true},
		{"no beads", "agents: {}\n", "", "repo", "", false},
		{"imported", "agents: {}\n", "svc", "", "ticket", false},
		{"import that failed part way", "agents: {}\n", "svc", "", "empty", true},
		{"stated", "tickets: {source: native}\n", "svc", "", "", false},
		{"beads at the checkout's top", "agents: {}\n", "repo", "repo", "", true},
		{"beads in a checkout of its own", "agents: {}\n", "svc", "repo", "", true},
		{"beads above the checkout", "agents: {}\n", "top", "repo", "", false},
		{"beads in a parent, no checkout", "agents: {}\n", "repo", "", "", false},
		{"no mola.yaml", "", "svc", "", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			top := t.TempDir()
			dirs := map[string]string{"top": top, "repo": filepath.Join(top, "repo"), "svc": filepath.Join(top, "repo", "svc")}
			if err := os.MkdirAll(dirs["svc"], 0o700); err != nil {
				t.Fatal(err)
			}
			for name, at := range map[string]string{".beads": c.beads, ".git": c.git} {
				if at != "" {
					if err := os.Mkdir(filepath.Join(dirs[at], name), 0o700); err != nil {
						t.Fatal(err)
					}
				}
			}
			if c.yaml != "" {
				if err := os.WriteFile(filepath.Join(dirs["svc"], "mola.yaml"), []byte(c.yaml), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			p, err := config.Load(dirs["svc"])
			if err != nil {
				t.Fatal(err)
			}
			if c.store != "" {
				s, err := Open(Path(p), OptionsFor(p))
				if err != nil {
					t.Fatal(err)
				}
				if c.store == "ticket" {
					mustCreate(t, s, Operator, New{Title: "a"})
				}
				s.Close()
			}
			src, err := SourceFor(p)
			if !c.wantRefused {
				if err != nil {
					t.Fatal(err)
				}
				src.Close()
				return
			}
			want := "found Beads tickets in " + filepath.Join(dirs[c.beads], ".beads") + " but none in " + Path(p)
			if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "mola ticket import -from-beads") {
				t.Fatal(err)
			}
			if _, err := os.Stat(p.Settings.StateDir); c.store == "" && !errors.Is(err, os.ErrNotExist) {
				t.Fatal("refusing created state:", err)
			}
		})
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

// A label change while the operator approves wins: the approval is guarded
// by the revision the operator saw.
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
	if err := ticket.Approve(ctx, r, p, nil, seen, ticket.Decide(p, seen, true)); !errors.Is(err, ticket.ErrChanged) {
		t.Fatal("approval won the race:", err)
	}
	if got, _ := s.Get(ctx, a.ID); slices.Contains(got.Labels, "approved") {
		t.Fatal("approved anyway:", got.Labels)
	}
}

// titles reads the open tickets' titles through src.
func titles(t *testing.T, src ticket.Source) []string {
	t.Helper()
	ts, err := src.List(t.Context(), StatusOpen)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, tk := range ts {
		out = append(out, tk.Title)
	}
	return out
}

// The native source keeps one handle across reads, and Close closes it: serve
// holds the source for its lifetime, so a handle per call would leak.
func TestSourceForNativeKeepsOneHandle(t *testing.T) {
	p := loadProject(t, "tickets: {source: native}\n")
	s, err := Open(Path(p), OptionsFor(p))
	if err != nil {
		t.Fatal(err)
	}
	mustCreate(t, s, Operator, New{Title: "a"})
	s.Close()
	src, err := SourceFor(p)
	if err != nil {
		t.Fatal(err)
	}
	l := src.(*lazy)
	titles(t, src)
	kept := l.src
	titles(t, src)
	if kept == nil || l.src != kept {
		t.Fatal("the second read opened another handle")
	}
	if err := src.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := kept.List(t.Context(), StatusOpen); err == nil {
		t.Fatal("Close left the handle open")
	}
	if _, err := src.List(t.Context(), StatusOpen); !errors.Is(err, errClosed) {
		t.Fatal("read after Close:", err)
	}
}

// A tickets.db deleted or replaced under a running serve is noticed: the
// source reads the new file, not the unlinked one it had open.
func TestSourceForNativeFollowsReplacedFile(t *testing.T) {
	ctx := t.Context()
	p := loadProject(t, "tickets: {source: native}\n")
	create := func(title string) Ticket {
		s, err := Open(Path(p), OptionsFor(p))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		return mustCreate(t, s, Operator, New{Title: title})
	}
	remove := func() {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if err := os.Remove(Path(p) + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
		}
	}
	create("old")
	src, err := SourceFor(p)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if got := titles(t, src); !slices.Equal(got, []string{"old"}) {
		t.Fatal("before:", got)
	}
	remove()
	if got := titles(t, src); got != nil {
		t.Fatal("deleted file still read:", got)
	}
	create("new")
	if got := titles(t, src); !slices.Equal(got, []string{"new"}) {
		t.Fatal("replaced file not read:", got)
	}
	// Replaced while open, with no read in between.
	remove()
	n := create("newer")
	if got := titles(t, src); !slices.Equal(got, []string{"newer"}) {
		t.Fatal("replaced file not read:", got)
	}
	if err := src.AddLabel(ctx, n.ID, "approved", ticket.Guard{Revision: "1"}); err != nil {
		t.Fatal("write into the current file:", err)
	}
	s, err := Open(Path(p), OptionsFor(p))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got, _ := s.Get(ctx, n.ID); !slices.Contains(got.Labels, "approved") {
		t.Fatal("the label went to the old file:", got)
	}
}
