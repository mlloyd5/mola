package server

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/trigger"
)

// counter has one new event after each cursor, as a cron trigger does.
type counter struct{ polls int }

func (c *counter) Interval() time.Duration { return 5 * time.Millisecond }
func (c *counter) Poll(_ context.Context, cursor string) ([]event.Event, string, error) {
	c.polls++
	return []event.Event{{ID: "after-" + cursor}}, strconv.Itoa(c.polls), nil
}

// setCap writes the settings.yaml of this test.
func setCap(t *testing.T, usd string) {
	t.Helper()
	path := os.Getenv("MOLA_SETTINGS")
	if !strings.HasPrefix(path, os.TempDir()) || filepath.Base(path) != "own.yaml" {
		path = filepath.Join(t.TempDir(), "own.yaml")
		t.Setenv("MOLA_SETTINGS", path)
	}
	if err := os.WriteFile(path, []byte("project_usd_per_day: "+usd+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// capped serves a flow with an agent whose calls have no known price, so each
// counts as $1, and one without an agent.
func capped(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{
		"mola.yaml":        "agents: {a: {harness: h}}\nharnesses: {h: {command: [cat]}}\n",
		"flows/agent.yaml": "steps: {s: {agent: a, prompt: hi}}\n",
		"flows/plain.yaml": "steps: {s: {shell: 'true'}}\n",
	} {
		path := filepath.Join(dir, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	p, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.DiscardHandler)
	return &Server{Engine: &engine.Engine{Project: p, Store: st, Log: log}, Log: log}
}

func TestNoNewEventsWithoutRoom(t *testing.T) {
	setCap(t, "2")
	s := capped(t)
	ctx, st, p := t.Context(), s.Engine.Store, &counter{}
	agent, plain := s.Engine.Project.Flows["agent"], s.Engine.Project.Flows["plain"]
	for range 2 {
		if runs, err := s.PollOnce(ctx, agent, p); err != nil || len(runs) != 1 || runs[0].Status != store.StatusSucceeded {
			t.Fatal(runs, err)
		}
	}
	for range 3 {
		runs, err := s.PollOnce(ctx, agent, p)
		if len(runs) != 0 || !errors.Is(err, store.ErrDailyCap) || !strings.Contains(err.Error(), "queued work goes on after midnight") {
			t.Fatal(runs, err)
		}
	}
	// Neither the trigger nor the queue has moved.
	cursor, err := st.Cursor(ctx, "agent")
	if items, ierr := st.Inbox(ctx); err != nil || ierr != nil || cursor != "2" || p.polls != 2 || len(items) != 0 {
		t.Fatal(cursor, p.polls, items, err, ierr)
	}
	// What costs nothing goes on.
	if runs, err := s.PollOnce(ctx, plain, p); err != nil || len(runs) != 1 {
		t.Fatal(runs, err)
	}
}

// Work that is already queued waits without using up its tries, and runs once
// there is room.
func TestQueuedWorkWaitsForRoom(t *testing.T) {
	setCap(t, "0.5")
	s := capped(t)
	ctx, st, fl := t.Context(), s.Engine.Store, s.Engine.Project.Flows["agent"]
	var evs []event.Event
	for _, id := range []string{"a", "b"} {
		evs = append(evs, event.Event{ID: id})
	}
	if err := st.Enqueue(ctx, "agent", "", "1", evs); err != nil {
		t.Fatal(err)
	}
	// One call takes the whole cap.
	runs, err := s.PollOnce(ctx, fl, offline{})
	if len(runs) != 1 || !errors.Is(err, store.ErrDailyCap) {
		t.Fatal(runs, err)
	}
	for range 5 { // more than a delivery has tries
		if runs, err = s.PollOnce(ctx, fl, offline{}); len(runs) != 0 || !errors.Is(err, store.ErrDailyCap) {
			t.Fatal(runs, err)
		}
	}
	items, err := st.Inbox(ctx)
	if err != nil || len(items) != 1 || items[0].State != "queued" || items[0].EventID != "b" || items[0].Attempts != 0 {
		t.Fatalf("%+v %v", items, err)
	}
	setCap(t, "9") // and a restart
	if s.Engine.Project, err = config.Load(s.Engine.Project.Dir); err != nil {
		t.Fatal(err)
	}
	if runs, err = s.PollOnce(ctx, s.Engine.Project.Flows["agent"], offline{}); len(runs) != 1 || runs[0].EventID != "b" || err.Error() != "offline" {
		t.Fatal(runs, err)
	}
}

func TestServeRecordsTheDailyCap(t *testing.T) {
	setCap(t, "0.5")
	s := capped(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { s.loop(ctx, s.Engine.Project.Flows["agent"], &counter{}); close(done) }()
	found := false
	for end := time.Now().Add(20 * time.Second); !found && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		errs, err := s.Engine.Store.PollErrors(ctx)
		if err != nil {
			t.Fatal(err)
		}
		found = strings.HasPrefix(errs["agent"].Error, "daily cap: $0.50 of $0.50")
	}
	cancel()
	<-done
	runs, err := s.Engine.Store.ListRuns(t.Context(), "agent", "", 10)
	if !found || err != nil || len(runs) != 1 {
		t.Fatal(found, len(runs), err)
	}
}

// The tickets that a person starts are refused before they are queued.
func TestPollTicketsWithoutRoom(t *testing.T) {
	setCap(t, "0.5")
	b, s := newNativeFiles(t, map[string]string{
		"mola.yaml":      "agents: {a: {harness: h}}\nharnesses: {h: {command: [cat]}}\nroutes: [{match: {}, flow: fix}]\n",
		"flows/fix.yaml": "trigger: {type: ticket}\nlimits: {objective_fields: [issue], max_objective_runs: 2}\nsteps:\n  s: {agent: a, prompt: hi}\n",
	}, func(src ticket.Source) ticket.Source { return src })
	c := &councilBoard{b, s}
	first, second := c.create("one"), c.create("two")
	c.approve(first)
	c.approve(second)
	fl, p := c.srv.Engine.Project.Flows["fix"], c.poll["fix"].(*trigger.Tickets)
	if runs, err := c.srv.PollTickets(t.Context(), fl, p, []string{first}); err != nil || len(runs) != 1 {
		t.Fatal(runs, err)
	}
	if runs, err := c.srv.PollTickets(t.Context(), fl, p, []string{second}); len(runs) != 0 || !errors.Is(err, store.ErrDailyCap) {
		t.Fatal(runs, err)
	}
	c.inboxEmpty()
}

func TestCouncilWithoutRoomIsNotAnAttempt(t *testing.T) {
	setCap(t, "3") // one round of three agents
	c := newCouncil(t, nil)
	first, second := c.create("one"), c.create("two")
	for range 5 { // more than an outage gets
		n, err := c.srv.Triage(t.Context(), c.src, store.CouncilDue)
		if !errors.Is(err, store.ErrDailyCap) || n > 1 {
			t.Fatal(n, err)
		}
	}
	judged := 0
	for _, id := range []string{first, second} { // which comes first is open
		if tk, d := c.read(id); d.State == ticket.Unapproved {
			judged++
		} else if d.State != ticket.Triaging || tk.Council.Tries != 0 || tk.Council.Note != "" {
			t.Fatalf("%+v %+v", tk.Council, d)
		}
	}
	if n := len(c.runs("triage")); judged != 1 || n != 1 {
		t.Fatal(judged, "judged in", n, "runs")
	}
}

// The room before a run is for one call. If the others don't fit any more, the
// ticket waits, without a failed attempt.
func TestCouncilStoppedByTheCap(t *testing.T) {
	setCap(t, "1.5")
	c := newCouncil(t, nil)
	id := c.create("one")
	n, err := c.srv.Triage(t.Context(), c.src, store.CouncilDue)
	var none *NoVerdict
	if n != 0 || !errors.Is(err, store.ErrDailyCap) || errors.As(err, &none) || len(c.runs("triage")) != 1 {
		t.Fatal(n, err)
	}
	if tk, d := c.read(id); d.State != ticket.Triaging || d.Stuck || tk.Council.Tries != 0 {
		t.Fatalf("%+v %+v", tk.Council, d)
	}
	setCap(t, "30")
	c.srv.Engine.Project, err = config.Load(c.dir)
	c.check(err)
	c.triage(1)
	c.want(id, ticket.Unapproved, "fix")
}
