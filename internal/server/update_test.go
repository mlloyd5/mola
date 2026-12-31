package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// merged is an accepted run whose work was merged on origin, together with a
// file that somebody else has pushed.
func merged(t *testing.T, settings string) (a *accepted, commit string) {
	t.Helper()
	a = newAccepted(t, settings, "", true)
	a.git("config", "user.name", "t")
	a.git("config", "user.email", "t@t")
	a.git("checkout", "-q", "--detach")
	a.write("theirs", "x")
	a.git("add", "theirs")
	a.git("commit", "-qm", "theirs")
	a.git("merge", "-q", "--no-ff", "-m", "merge", "work")
	commit = a.git("rev-parse", "HEAD")
	a.git("checkout", "-q", "main")
	a.exec("UPDATE acceptances SET merged=?, base='main'", commit)
	return a, commit
}

func (a *accepted) write(name, text string) {
	a.t.Helper()
	a.check(os.WriteFile(filepath.Join(a.dir, name), []byte(text), 0o644))
}

const mergesAndCloses = "autonomy: {close: accepted, deliver: merge}\n"

func TestSettlerUpdatesTheCheckout(t *testing.T) {
	a, commit := merged(t, mergesAndCloses)
	a.write("notes", "of the owner, in no commit")
	a.check(a.settler.Settle(t.Context()))
	if head := a.git("rev-parse", "HEAD"); head != commit || a.git("symbolic-ref", "--short", "HEAD") != "main" {
		t.Fatal(head)
	}
	a.want(ticketdb.StatusClosed, store.AcceptanceDone, "")

	// Whoever closes tickets themselves gets the work all the same.
	a, commit = merged(t, "autonomy: {deliver: merge}\n")
	a.check(a.settler.Settle(t.Context()))
	if a.git("rev-parse", "HEAD") != commit {
		t.Fatal("the checkout is behind")
	}
	a.want(ticketdb.StatusInProgress, store.AcceptancePending, "")

	// Work without a ticket has nothing more to wait for.
	a, commit = merged(t, "autonomy: {deliver: merge}\n")
	a.exec("UPDATE acceptances SET ticket=?", "")
	a.check(a.settler.Settle(t.Context()))
	if a.git("rev-parse", "HEAD") != commit {
		t.Fatal("the checkout is behind")
	}
	a.want(ticketdb.StatusInProgress, store.AcceptanceDone, "")
}

// The owner's files and branches come first. Mola waits, says why, and goes on
// once nothing is in the way.
func TestSettlerWaitsForTheOwner(t *testing.T) {
	for name, c := range map[string]struct{ block, free, why string }{
		"another branch": {"git checkout -qb mine", "git checkout -q main", "it is on mine, not on main"},
		"no branch":      {"git checkout -q --detach", "git checkout -q main", "it is on no branch, not on main"},
		"a new file":     {"echo mine >theirs", "rm theirs", "git merge --ff-only: "},
		"an ignored file": {"echo mine >theirs; echo theirs >>.git/info/exclude", "rm theirs",
			"git merge --ff-only: "},
		"own commits": {"git commit -q --allow-empty -m mine", "git reset -q --hard HEAD~1", "git merge --ff-only: "},
		"submodules": {"git init -q sub; git -C sub commit -q --allow-empty -m x; git add sub; git commit -qm sub", "git reset -q --hard HEAD~1; rm -rf sub",
			"it has submodules"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("GIT_CONFIG_COUNT", "2")
			t.Setenv("GIT_CONFIG_KEY_0", "user.name")
			t.Setenv("GIT_CONFIG_VALUE_0", "t")
			t.Setenv("GIT_CONFIG_KEY_1", "user.email")
			t.Setenv("GIT_CONFIG_VALUE_1", "t@t")
			a, commit := merged(t, mergesAndCloses)
			a.sh(c.block)
			before := a.git("rev-parse", "HEAD")
			a.check(a.settler.Settle(t.Context()))
			a.want(ticketdb.StatusInProgress, store.AcceptancePending, c.why)
			if b, err := os.ReadFile(filepath.Join(a.dir, "theirs")); err == nil && string(b) != "mine\n" {
				t.Fatalf("overwritten: %q", b)
			}
			if a.git("rev-parse", "HEAD") != before {
				t.Fatal("it moved")
			}
			a.sh(c.free)
			a.check(a.settler.Settle(t.Context()))
			if a.git("rev-parse", "HEAD") != commit {
				t.Fatal("the checkout is behind")
			}
			a.want(ticketdb.StatusClosed, store.AcceptanceDone, "")
		})
	}
}

// While a run is going on, its agents are compared with this checkout.
func TestSettlerWaitsForRuns(t *testing.T) {
	a, commit := merged(t, mergesAndCloses)
	alone, err := engine.WithoutRuns(a.settler.Project.Settings.StateDir, func() error { return a.settler.Settle(t.Context()) })
	if !alone || err != nil {
		t.Fatal(alone, err)
	}
	a.want(ticketdb.StatusInProgress, store.AcceptancePending, "a run is going on")
	// The owner can still pull, and the reason is gone then.
	own(t, "autonomy: {deliver: merge}\n")
	a.git("merge", "-q", "--ff-only", commit)
	a.check(a.settler.Settle(t.Context()))
	got, err := a.srv.Engine.Store.Acceptance(t.Context(), a.run)
	if err != nil || got.Reason != "" || got.State != store.AcceptancePending {
		t.Fatal(got, err)
	}
}

func TestSettlerUpdatesOnlyIfAllowed(t *testing.T) {
	for _, settings := range []string{"", "autonomy: {close: accepted}\n", "autonomy: {close: accepted, deliver: pr}\n"} {
		a, _ := merged(t, settings)
		a.check(a.settler.Settle(t.Context()))
		if a.git("rev-parse", "HEAD") != a.was {
			t.Error("moved the checkout with", settings)
		}
		a.want(ticketdb.StatusInProgress, store.AcceptancePending, "")
	}
}

// Work leaves the computer only for a ticket that is as the run got it, and only
// in the last stage.
func TestDeliverable(t *testing.T) {
	const stages = "tickets: {stages: [build, test]}\n"
	for name, c := range map[string]struct {
		project string
		labels  []string
		prepare func(a *accepted) error
		want    string
	}{
		"no stages":   {},
		"last stage":  {project: stages, labels: []string{"stage:test"}},
		"first stage": {project: stages, labels: []string{"stage:build"}, want: "the next stage is test"},
		"no stage":    {project: stages, want: "it has no stage label"},
		"two stages":  {project: stages, labels: []string{"stage:build", "stage:test"}, want: "stage"},
		"another run": {prepare: func(a *accepted) error { a.run = "other"; return nil }, want: `run "other" not found`},
		"edited": {prepare: func(a *accepted) error {
			title := "Something else"
			_, err := a.s.Edit(t.Context(), op, a.id, ticket.Guard{}, ticketdb.Edit{Title: &title})
			return err
		}, want: "it changed after run"},
		"gone": {prepare: func(a *accepted) error { a.id = "t-none"; return nil }, want: "t-none"},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAccepted(t, mergesAndCloses, c.project, true, c.labels...)
			if c.prepare != nil {
				a.check(c.prepare(a))
			}
			why, err := a.settler.Deliverable(t.Context(), a.run, a.id)
			if err != nil {
				why = err.Error()
			}
			if (why == "") != (c.want == "") || !strings.Contains(why, c.want) {
				t.Fatalf("%q, want %q", why, c.want)
			}
		})
	}
}
