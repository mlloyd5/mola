package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	a.git("update-ref", "refs/remotes/origin/main", commit)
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
		"own commits": {"git commit -q --allow-empty -m mine", "git reset -q --hard HEAD~1", "main has 1 commit that origin doesn't (mine): run git pull, and then git push"},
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
		// What was in the way before isn't the reason any more.
		a.exec("UPDATE acceptances SET reason='it is on parser, not on main'")
		a.check(a.settler.Settle(t.Context()))
		if a.git("rev-parse", "HEAD") != a.was {
			t.Error("moved the checkout with", settings)
		}
		a.want(ticketdb.StatusInProgress, store.AcceptancePending, "your settings don't let Mola update it, so run git pull --ff-only")
	}
}

// Whoever closes tickets themselves has nothing to wait for after that, and Mola
// would look for the merge at each poll.
func TestSettlerEndsWhatTheOwnerHasSettled(t *testing.T) {
	for _, settings := range []string{"autonomy: {deliver: merge}\n", ""} {
		a, commit := merged(t, settings)
		a.git("merge", "-q", "--ff-only", commit)
		a.check(a.settler.Settle(t.Context()))
		a.want(ticketdb.StatusInProgress, store.AcceptancePending, "")
		_, err := a.s.CloseTicket(t.Context(), op, a.id, ticket.Guard{}, false, "")
		a.check(err)
		a.check(a.settler.Settle(t.Context()))
		a.want(ticketdb.StatusClosed, store.AcceptanceLeft, "the run no longer holds it")
	}
	// The checkout still needs the merge.
	a, commit := merged(t, "autonomy: {deliver: merge}\n")
	a.git("checkout", "-q", "-b", "mine")
	_, err := a.s.CloseTicket(t.Context(), op, a.id, ticket.Guard{}, false, "")
	a.check(err)
	a.check(a.settler.Settle(t.Context()))
	a.want(ticketdb.StatusClosed, store.AcceptancePending, "it is on mine")
	a.git("checkout", "-q", "main")
	a.check(a.settler.Settle(t.Context()))
	if a.git("rev-parse", "HEAD") != commit {
		t.Fatal("the checkout is behind")
	}
}

// Mola was stopped during the push, so it can't tell whether origin has the merge.
// It must not put it into the checkout then.
func TestSettlerWaitsForAMergeThatNobodySaw(t *testing.T) {
	cut := func() (*accepted, string) {
		a, commit := merged(t, mergesAndCloses)
		a.git("update-ref", "refs/remotes/origin/main", a.was)
		a.exec("UPDATE runs SET status='failed'")
		a.check(a.settler.Settle(t.Context()))
		if a.git("rev-parse", "HEAD") != a.was {
			t.Fatal("moved the checkout")
		}
		a.want(ticketdb.StatusInProgress, store.AcceptancePending, Unseen)
		return a, commit
	}
	a, commit := cut()
	a.git("update-ref", "refs/remotes/origin/main", commit) // git fetch
	a.check(a.settler.Settle(t.Context()))
	if a.git("rev-parse", "HEAD") != commit {
		t.Fatal("the checkout is behind")
	}
	a.want(ticketdb.StatusClosed, store.AcceptanceDone, "")
	// It isn't there, so the owner lets the ticket start again.
	a, _ = cut()
	_, err := a.s.Release(t.Context(), op, a.id, ticket.Guard{})
	a.check(err)
	a.check(a.settler.Settle(t.Context()))
	a.want(ticketdb.StatusOpen, store.AcceptanceLeft, "the run no longer holds it")
	// Without a ticket, nothing the owner does would end it.
	a, commit = cut()
	a.exec("UPDATE acceptances SET ticket=?", "")
	for _, c := range []struct {
		ago   time.Duration
		state string
	}{{23 * time.Hour, store.AcceptancePending}, {25 * time.Hour, store.AcceptanceLeft}} {
		a.exec("UPDATE acceptances SET at=?", time.Now().Add(-c.ago).UTC().Format("2006-01-02T15:04:05.000Z"))
		a.check(a.settler.Settle(t.Context()))
		got, err := a.srv.Engine.Store.Acceptance(t.Context(), a.run)
		if err != nil || got.State != c.state {
			t.Fatal(c.ago, got, err)
		}
		if c.state == store.AcceptanceLeft && got.Reason != "nobody has seen commit "+commit[:12]+" on main of origin within a day, so run git pull to see whether it is there" {
			t.Error(got.Reason)
		}
	}
}

// The repository can be a new clone, while the state directory was kept.
func TestSettlerPassesOverAMergeThatIsGone(t *testing.T) {
	a, commit := merged(t, mergesAndCloses)
	gone := strings.Repeat("1", 40)
	a.exec("INSERT INTO acceptances(run_id,ticket,head,project_head,reviewed,at,merged,base) VALUES('gone','',?,'',1,'',?,'main')", gone, gone)
	a.check(a.settler.Settle(t.Context()))
	if a.git("rev-parse", "HEAD") != commit {
		t.Fatal("the checkout is behind")
	}
	a.want(ticketdb.StatusClosed, store.AcceptanceDone, "")
	if got, err := a.srv.Engine.Store.Acceptance(t.Context(), "gone"); err != nil || got.State != store.AcceptancePending || got.Reason != Unseen {
		t.Fatal(got, err)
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

// Without close: accepted, work that nobody merged waits for its owner. Looking for
// it at each poll of each flow would be for nothing.
func TestSettlerAsksGitOnlyIfItCanGoOn(t *testing.T) {
	for settings, asks := range map[string]bool{"autonomy: {deliver: merge}\n": false, mergesAndCloses: true} {
		t.Run(settings, func(t *testing.T) {
			a := newAccepted(t, settings, "", true)
			bin := t.TempDir()
			asked := filepath.Join(bin, "asked")
			a.check(os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho x >>'"+asked+"'\nexit 1\n"), 0o755))
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			a.check(a.settler.Settle(t.Context()))
			if _, err := os.Stat(asked); (err == nil) != asks {
				t.Error(err)
			}
		})
	}
}
