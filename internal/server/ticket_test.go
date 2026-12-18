package server

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/trigger"
)

type issue map[string]any

// A stub bd serves tickets from a file, so a test can change them between
// queueing and running.
type board struct {
	t    *testing.T
	dir  string
	srv  *Server
	poll map[string]trigger.Poller
}

const ticketFlow = "trigger: {type: ticket}\nlimits: {objective_fields: [issue], max_objective_runs: 2}\nsteps:\n  s: {shell: 'true'}\n"

func newBoard(t *testing.T) *board {
	return newBoardWith(t, map[string]string{
		"mola.yaml":      "routes:\n  - {match: {type: bug}, flow: fix}\n  - {match: {type: task}, flow: plan}\n",
		"flows/fix.yaml": ticketFlow, "flows/plan.yaml": ticketFlow,
	})
}

// newBoardWith sets up a project from files, plus the stub bd.
func newBoardWith(t *testing.T, files map[string]string) *board {
	t.Helper()
	b := &board{t: t, dir: t.TempDir(), poll: map[string]trigger.Poller{}}
	files["bin/bd"] = "#!/bin/sh\ntest ! -e \"$BOARD/down\" || { echo 'database is down' >&2; exit 1; }\ncat \"$BOARD/issues.json\"\n"
	for name, body := range files {
		path := filepath.Join(b.dir, name)
		b.check(os.MkdirAll(filepath.Dir(path), 0o700))
		b.check(os.WriteFile(path, []byte(body), 0o700))
	}
	t.Setenv("BOARD", b.dir)
	t.Setenv("PATH", filepath.Join(b.dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	p, err := config.Load(b.dir)
	b.check(err)
	st, err := store.Open(filepath.Join(b.dir, "db"))
	b.check(err)
	t.Cleanup(func() { st.Close() })
	b.srv = &Server{Engine: &engine.Engine{Project: p, Store: st, Log: slog.Default()}, Log: slog.Default()}
	for name, fl := range p.Flows {
		b.poll[name], err = trigger.For(p, fl, b.srv.Verdicts())
		b.check(err)
	}
	return b
}

func (b *board) check(err error) {
	b.t.Helper()
	if err != nil {
		b.t.Fatal(err)
	}
}

func (b *board) set(issues ...issue) {
	b.t.Helper()
	data, err := json.Marshal(issues)
	b.check(err)
	b.check(os.WriteFile(filepath.Join(b.dir, "issues.json"), data, 0o600))
}

// queue polls and saves events without running them.
func (b *board) queue(flow string) int {
	b.t.Helper()
	ctx := b.t.Context()
	evs, next, err := b.poll[flow].Poll(ctx, "")
	b.check(err)
	b.check(b.srv.Engine.Store.Enqueue(ctx, flow, "", next, evs))
	return len(evs)
}

func (b *board) run(flow string) int {
	b.t.Helper()
	runs, err := b.srv.PollOnce(b.t.Context(), b.srv.Engine.Project.Flows[flow], b.poll[flow])
	b.check(err)
	return len(runs)
}

func ready(typ, revision string, labels ...string) issue {
	return issue{"id": "x-1", "title": "T", "issue_type": typ, "status": "open", "priority": 1, "revision": revision, "updated_at": "day " + revision, "labels": labels}
}

func TestTicketsReachOneFlowOnce(t *testing.T) {
	b := newBoard(t)
	b.set(ready("bug", "1"))
	if b.run("fix")+b.run("plan") != 0 {
		t.Fatal("ran without approval")
	}
	b.set(ready("bug", "1", "approved"))
	if b.run("plan") != 0 || b.run("fix") != 1 || b.run("fix") != 0 {
		t.Fatal("want exactly one run, in fix")
	}
	// An unclaimed ticket that keeps changing is bounded by the objective.
	for _, rev := range []string{"2", "3", "4"} {
		b.set(ready("bug", rev, "approved"))
		b.run("fix")
	}
	runs, err := b.srv.Engine.Store.ListRuns(t.Context(), "fix", 10)
	b.check(err)
	ok := 0
	for _, r := range runs {
		if r.Status == store.StatusSucceeded {
			ok++
		}
	}
	if ok != 2 {
		t.Fatalf("want 2 successful runs per ticket, got %d of %d", ok, len(runs))
	}
}

func TestQueuedTicketIsRecheckedBeforeRunning(t *testing.T) {
	approved := ready("bug", "1", "approved")
	assigned := ready("bug", "1", "approved")
	assigned["assignee"] = "someone"
	for name, now := range map[string][]issue{
		"approval withdrawn":    {ready("bug", "1")},
		"moved to another flow": {ready("task", "1", "approved")},
		"assigned":              {assigned},
		"gone":                  {},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBoard(t)
			b.set(approved)
			if b.queue("fix") != 1 {
				t.Fatal("not queued")
			}
			b.set(now...)
			if b.run("fix") != 0 {
				t.Fatal("ran a ticket that is no longer wanted")
			}
			if items, err := b.srv.Engine.Store.Inbox(t.Context()); err != nil || len(items) != 0 {
				t.Fatal(items, err)
			}
			// Restoring the same revision must make it eligible again.
			b.set(approved)
			if b.run("fix") != 1 {
				t.Fatal("restored ticket did not run")
			}
		})
	}
}

func TestEditedTicketRunsWithNewContent(t *testing.T) {
	b := newBoard(t)
	b.set(ready("bug", "1", "approved"))
	b.queue("fix")
	b.set(ready("bug", "2", "approved"))
	if n := b.run("fix"); n != 1 {
		t.Fatal("want only the edited revision to run, got", n)
	}
	runs, err := b.srv.Engine.Store.ListRuns(t.Context(), "fix", 10)
	b.check(err)
	if !strings.Contains(runs[0].Event, `"revision":"2"`) {
		t.Fatal(runs[0].Event)
	}
}

// A label change that keeps the same flow must still reach the run.
func TestQueuedTicketRunsWithCurrentLabels(t *testing.T) {
	b := newBoard(t)
	b.set(ready("bug", "1", "approved"))
	b.queue("fix")
	b.set(ready("bug", "1", "approved", "security"))
	if b.run("fix") != 1 {
		t.Fatal("did not run")
	}
	runs, err := b.srv.Engine.Store.ListRuns(t.Context(), "fix", 10)
	b.check(err)
	if !strings.Contains(runs[0].Event, `"labels":["approved","security"]`) {
		t.Fatal(runs[0].Event)
	}
}

func TestBeadsOutageKeepsTicketQueued(t *testing.T) {
	b := newBoard(t)
	b.set(ready("bug", "1", "approved"))
	b.queue("fix")
	down := filepath.Join(b.dir, "down")
	b.check(os.WriteFile(down, nil, 0o600))
	// More failures than the three claims a delivery is normally allowed.
	for range 5 {
		_, err := b.srv.PollOnce(t.Context(), b.srv.Engine.Project.Flows["fix"], b.poll["fix"])
		if err == nil || !strings.Contains(err.Error(), "database is down") {
			t.Fatal(err)
		}
	}
	items, err := b.srv.Engine.Store.Inbox(t.Context())
	b.check(err)
	if len(items) != 1 || items[0].State != "queued" || items[0].Attempts != 0 {
		t.Fatal(items)
	}
	b.check(os.Remove(down))
	if b.run("fix") != 1 {
		t.Fatal("did not recover")
	}
}
