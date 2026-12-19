package main

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// Drive examples/tickets from approval to completion, as TestBeadsRouting
// drives examples/beads, with no program outside this test binary but sh:
// the flows' "$MOLA_BIN" ticket steps run it as mola (see TestMain).
func TestTicketsExample(t *testing.T) {
	ticketEnv(t)
	t.Setenv("MOLA_TEST_MAIN", "1")
	t.Setenv("MOLA_PROJECTS", filepath.Join(t.TempDir(), "projects.yaml"))
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	sh, err := exec.LookPath("sh")
	check(err)
	bin := t.TempDir()
	check(os.Symlink(sh, filepath.Join(bin, "sh")))
	t.Setenv("PATH", bin)

	// Only what the repository holds: running the quick start in place
	// leaves an ignored .mola/ with the reader's tickets and runs.
	repo := filepath.Join(t.TempDir(), "work")
	check(os.CopyFS(filepath.Join(repo, "flows"), os.DirFS("../../examples/tickets/flows")))
	yaml, err := os.ReadFile("../../examples/tickets/mola.yaml")
	check(err)
	check(os.WriteFile(filepath.Join(repo, "mola.yaml"), yaml, 0o600))
	if _, err := mola(t, "", "-C", repo, "validate"); err != nil {
		t.Fatal(err)
	}

	bug := ok(t, repo, "", "new", "Crash on empty input", "-type", "bug", "-p", "1", "-label", "approved")
	later := ok(t, repo, "", "new", "Follow-up", "-type", "task", "-blocked-by", bug, "-label", "approved")
	draft := ok(t, repo, "", "new", "Draft idea", "-type", "feature")
	chore := ok(t, repo, "", "new", "Tidy", "-type", "chore", "-label", "approved")
	low := ok(t, repo, "", "new", "Someday", "-type", "task", "-p", "3", "-label", "approved")
	if !strings.HasPrefix(bug, "demo-") {
		t.Fatal("the example's prefix is not used:", bug)
	}

	proj, err := config.Load(repo)
	check(err)
	// Ticket fields reach a shell only through quote, so an ID is one word
	// and nothing in a title or description is run.
	quoted := regexp.MustCompile(`\{\{-?\s*quote\s+\.Event\.\w+\s*-?\}\}`)
	for _, fl := range proj.Flows {
		for _, st := range fl.Steps {
			for _, cmd := range []string{st.Shell, st.Gate, st.Score} {
				if strings.Contains(quoted.ReplaceAllString(cmd, ""), ".Event.") {
					t.Errorf("%s/%s puts an event field in a shell unquoted: %s", fl.Name, st.ID, cmd)
				}
			}
		}
	}
	routes := func() map[string]string {
		t.Helper()
		var out strings.Builder
		check(cmdRoute(t.Context(), proj, []string{"-json"}, &out))
		var rows []routeRow
		check(json.Unmarshal([]byte(out.String()), &rows))
		got := map[string]string{}
		for _, r := range rows {
			got[r.Ticket] = r.destination()
		}
		return got
	}
	want := map[string]string{bug: "→ fix", later: "waiting (plan)", draft: "unapproved (plan)", chore: "unrouted", low: "unrouted"}
	if got := routes(); !maps.Equal(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	if _, err := os.Stat(filepath.Join(repo, ".mola", "mola.db")); !os.IsNotExist(err) {
		t.Fatal("the dry run created state", err)
	}

	// The first step claims from the event file; the last one notes the run.
	poll := func(flow, id string) string {
		t.Helper()
		_, err := mola(t, "", "-C", repo, "poll", flow)
		check(err)
		got := show(t, repo, id)
		owner, claimed := strings.CutPrefix(got.Assignee, ticket.ClaimPrefix)
		if !claimed || got.Status != "in_progress" {
			t.Fatalf("%s not claimed: %+v", id, got)
		}
		if len(got.Notes) == 0 {
			t.Fatalf("%s not noted", id)
		}
		if n := got.Notes[len(got.Notes)-1]; n.Actor != ticket.ClaimPrefix+owner || n.Text != "Local result: mola show "+owner+" (awaiting review)" {
			t.Fatalf("%s not noted by its run: %+v", id, got.Notes)
		}
		return owner
	}
	_, err = mola(t, "", "-C", repo, "poll", "plan")
	check(err)
	owner := poll("fix", bug)
	for _, id := range []string{later, draft, chore, low} {
		if got := show(t, repo, id); got.Assignee != "" || got.Status != "open" || got.Revision != "1" {
			t.Fatalf("%s should be untouched: %+v", id, got)
		}
	}
	if _, ok := routes()[bug]; ok {
		t.Fatal("a claimed ticket is still routed")
	}

	// The Work screen connects the ticket to its finished run.
	st, err := store.Open(filepath.Join(proj.Settings.StateDir, "mola.db"))
	check(err)
	defer st.Close()
	eng := &engine.Engine{Project: proj, Store: st}
	find := func(id, state string) routeRow {
		t.Helper()
		rows, err := workRows(t.Context(), eng)
		check(err)
		for _, r := range rows {
			if r.Ticket == id {
				if r.state() != state {
					t.Fatalf("%s is %s, want %s", id, r.state(), state)
				}
				return r
			}
		}
		t.Fatal("missing", id)
		return routeRow{}
	}
	if r := find(bug, workReview); r.run.ID != owner {
		t.Fatal("wrong run:", r.run.ID, owner)
	}
	find(draft, workUnapproved)
	find(later, workWaiting)

	// Releasing from a terminal offers the bug again at its new revision,
	// up to three runs; closing it unblocks the follow-up.
	for range 2 {
		ok(t, repo, "", "release", bug)
		if got := routes()[bug]; got != "→ fix" {
			t.Fatal("released bug:", got)
		}
		if next := poll("fix", bug); next == owner {
			t.Fatal("the same run claimed twice")
		}
	}
	ok(t, repo, "", "release", bug)
	_, err = mola(t, "", "-C", repo, "poll", "fix")
	check(err)
	runs, err := st.ListRuns(t.Context(), "fix", 10)
	check(err)
	if len(runs) != 4 || runs[0].Status != "limit" || runs[1].Status == "limit" {
		t.Fatalf("want a fourth run stopped by the limit: %+v", runs)
	}
	if got := show(t, repo, bug); got.Assignee != "" || got.Status != "open" {
		t.Fatalf("claimed past the limit: %+v", got)
	}
	ok(t, repo, "", "close", bug, "-note", "Checked the fix")
	if got := routes()[later]; got != "→ plan" {
		t.Fatal("follow-up:", got)
	}

	// The same decisions, as the dashboard makes them.
	src, err := ticketdb.SourceFor(proj)
	check(err)
	defer src.Close()
	seen := find(draft, workUnapproved)
	check(ticket.Approve(t.Context(), src, proj, seen.t, seen.Decision))
	find(draft, workRouted)
	check(ticket.Hold(t.Context(), src, "approved", draft))
	find(draft, workUnapproved)
	owner = poll("plan", later)
	claimed := find(later, workReview)
	ok(t, repo, "", "edit", later, "-acceptance", "a new requirement")
	if err := ticket.Complete(t.Context(), src, claimed.t, claimed.run.ID); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatal("closed a ticket whose requirements changed", err)
	}
	claimed = find(later, workReview)
	check(ticket.Complete(t.Context(), src, claimed.t, claimed.run.ID))
	got := show(t, repo, later)
	if got.Status != "closed" || got.Notes[len(got.Notes)-1].Text != "Operator accepted Mola run "+owner {
		t.Fatalf("%+v", got)
	}
	want = map[string]string{draft: "unapproved (plan)", chore: "unrouted", low: "unrouted"}
	if got := routes(); !maps.Equal(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}
