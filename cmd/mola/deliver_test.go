package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// deliverExample is a copy of examples/hands-off with a repository on this
// computer as origin.
func deliverExample(t *testing.T, settings string) string {
	t.Helper()
	ticketEnv(t)
	ownSettings(t, settings)
	dir, origin := exampleCopy(t, "hands-off"), filepath.Join(t.TempDir(), "origin.git")
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"config", "user.name", "Demo"}, {"config", "user.email", "demo@example.invalid"},
		{"add", "."}, {"commit", "-qm", "Start"}, {"init", "-q", "--bare", "-b", "main", origin}, {"remote", "add", "origin", origin}, {"push", "-q", "origin", "main"}} {
		gitIn(t, dir, args...)
	}
	return dir
}

// validated is all that mola validate prints, with the warnings.
func validated(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-C", dir, "validate")
	cmd.Env = append(os.Environ(), "MOLA_TEST_MAIN=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return string(out)
}

func TestDeliverWarnings(t *testing.T) {
	const merges = "autonomy: {deliver: merge}\n"
	dir := deliverExample(t, merges)
	both := func(want string) {
		t.Helper()
		shown, err := mola(t, "", "-C", dir, "settings")
		if err != nil {
			t.Fatal(err)
		}
		for _, out := range []string{validated(t, dir), shown} {
			if want == "" && strings.Contains(out, "autonomy.deliver: ") || !strings.Contains(out, want) {
				t.Errorf("want %q in\n%s", want, out)
			}
		}
	}
	both("")
	both("It merges accepted work into the default branch of origin")
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "Mine")
	both("autonomy.deliver: nothing can be pushed now: main has 1 commit that origin doesn't (Mine); push them first")
	gitIn(t, dir, "checkout", "-q", "-b", "parser")
	both("autonomy.deliver: nothing can be pushed now: the project's checkout is on parser and has 1 commit that main on origin doesn't (Mine): switch back to main")
	gitIn(t, dir, "checkout", "-q", "main")
	if out := validated(t, dir); !strings.Contains(out, "warning: autonomy.deliver: ") {
		t.Error(out)
	}
	gitIn(t, dir, "remote", "remove", "origin")
	both("autonomy.deliver: the project has no remote origin")
	gitIn(t, dir, "remote", "add", "origin", t.TempDir())
	ownSettings(t, "autonomy: {deliver: pr}\n")
	both("autonomy.deliver: origin is a directory, and only GitHub has pull requests, so nothing can be pushed")
	ownSettings(t, merges)

	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n[ \"$1\" != version ] || { echo git version 2.37.1; exit; }\nexec "+git+" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	const old = "autonomy.deliver: merge needs Git 2.38 or newer, and this is 2.37.1"
	both(old)
	if out, err := mola(t, "", "-C", dir, "doctor"); err == nil || !strings.Contains(out, "problem: "+old) {
		t.Error(out, err)
	}
	// Whoever doesn't ask for it hears nothing about it.
	for _, settings := range []string{"", "autonomy: {close: accepted}\n"} {
		ownSettings(t, settings)
		both("")
		if out, err := mola(t, "", "-C", dir, "doctor"); err != nil || strings.Contains(out, "\ngit\n") {
			t.Error(out, err)
		}
	}
}

func TestStatusShowsWhatWaitsForTheCheckout(t *testing.T) {
	dir := deliverExample(t, "")
	st, err := store.Open(filepath.Join(dir, ".mola", "mola.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	gitIn(t, dir, "checkout", "-q", "--detach")
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "merge")
	commit := gitIn(t, dir, "rev-parse", "HEAD")
	gitIn(t, dir, "push", "-q", "origin", "HEAD:main")
	gitIn(t, dir, "checkout", "-q", "main")
	now := time.Now()
	r := &store.Run{ID: "20261231-000000-aaaaaa", Flow: "ticket", EventID: "x", Status: store.StatusRunning, StartedAt: now}
	if err := st.StartRun(t.Context(), r, ""); err != nil {
		t.Fatal(err)
	}
	r.Status, r.FinishedAt = store.StatusSucceeded, &now
	if err := st.Finalize(t.Context(), r, nil, false, &store.Acceptance{RunID: r.ID, Commit: commit, Merged: commit, Base: "main"}); err != nil {
		t.Fatal(err)
	}
	const line = "merged, waiting for your checkout"
	status := func(args ...string) string {
		t.Helper()
		out, err := mola(t, "", append([]string{"-C", dir, "status"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	contains(t, status(), "run "+r.ID+": "+line+": mola serve updates it, or run git pull --ff-only\n")
	if err := st.HoldAcceptance(t.Context(), r.ID, "it is on parser, not on main"); err != nil {
		t.Fatal(err)
	}
	contains(t, status(), line+": it is on parser, not on main; then mola serve updates it, or run git pull --ff-only\n")
	if err := st.HoldAcceptance(t.Context(), r.ID, "your settings don't let Mola update it, so run git pull --ff-only"); err != nil {
		t.Fatal(err)
	}
	contains(t, status(), line+": your settings don't let Mola update it, so run git pull --ff-only\n")
	if out := status("-json"); strings.Contains(out, "merged") {
		t.Error(out)
	}
	gitIn(t, dir, "merge", "-q", "--ff-only", commit)
	if out := status(); strings.Contains(out, line) {
		t.Error(out)
	}
	// One that this repository doesn't know hides nothing else.
	r2, gone := *r, strings.Repeat("1", 40)
	r2.ID, r2.Status, r2.FinishedAt = "20261231-000001-bbbbbb", store.StatusRunning, nil
	if err := st.StartRun(t.Context(), &r2, ""); err != nil {
		t.Fatal(err)
	}
	r2.Status, r2.FinishedAt = store.StatusSucceeded, &now
	if err := st.Finalize(t.Context(), &r2, nil, false, &store.Acceptance{RunID: r2.ID, Commit: gone, Merged: gone, Base: "main"}); err != nil {
		t.Fatal(err)
	}
	contains(t, status(), "run "+r2.ID+": perhaps merged into main on origin as 111111111111: nobody has seen it there yet, so run git pull\n")
}

// While the work of a ticket isn't in the checkout yet, closing it would start
// the next one without it. And one that may be merged must not be done again.
func TestPlanStatusWaitsForTheCheckout(t *testing.T) {
	const merges, closes = "autonomy: {deliver: merge}\n", "autonomy: {deliver: merge, close: accepted}\n"
	merge := strings.Repeat("1", 40)
	const pr = "Please merge https://pr with a merge commit, and pull that into the project's checkout; Mola then takes care of ticket t."
	for name, c := range map[string]struct {
		settings, status, reason, output string
		merged                           bool
		want                             []string
		never                            string
	}{
		"behind, Mola closes": {closes, store.StatusSucceeded, "it is on parser, not on main", "", true, []string{"finished (accepted); accepted and merged, waiting for your checkout: it is on parser"}, "ticket close"},
		"behind, you close":   {merges, store.StatusSucceeded, "it is on parser, not on main", "", true, []string{"waiting for your checkout: it is on parser", "; after that mola ticket close"}, ""},
		"pull request":        {closes, store.StatusSucceeded, "", pr, false, []string{"Please merge https://pr", "Mola then takes care of ticket"}, "ticket close"},
		"nothing in the way":  {merges, store.StatusSucceeded, "", "", true, []string{"check it with mola show", "then mola ticket close"}, ""},
		"cut off":             {closes, store.StatusFailed, "", "", true, []string{"it may have merged its work into main on origin as 111111111111: run git pull, and if that is there, Mola takes care of the ticket. Only if it isn't, mola ticket release"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := deliverExample(t, c.settings)
			if _, err := mola(t, "", "-C", dir, "ticket", "new", "Something", "-type", "task", "-label", "approved"); err != nil {
				t.Fatal(err)
			}
			p, err := config.Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			st, err := store.Open(filepath.Join(dir, ".mola", "mola.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			tickets, err := operator{p: p}.tickets()
			if err != nil {
				t.Fatal(err)
			}
			defer tickets.Close()
			list, err := tickets.Ready(t.Context())
			if err != nil || len(list) != 1 {
				t.Fatal(list, err)
			}
			now := time.Now()
			r := &store.Run{ID: "20261231-000000-aaaaaa", Flow: "ticket", EventID: "x", Status: store.StatusRunning, StartedAt: now}
			if err := st.StartRun(t.Context(), r, ""); err != nil {
				t.Fatal(err)
			}
			if _, err := tickets.Claim(t.Context(), ticketdb.Actor{Run: r.ID}, list[0].ID, strconv.FormatInt(list[0].Revision, 10)); err != nil {
				t.Fatal(err)
			}
			a := store.Acceptance{RunID: r.ID, Ticket: list[0].ID, Commit: merge}
			if c.merged {
				a.Merged, a.Base = merge, "main"
			}
			if c.status == store.StatusFailed {
				if err := st.ExpectMerge(t.Context(), a); err != nil {
					t.Fatal(err)
				}
			} else {
				out, _ := json.Marshal(engine.Acceptance{Accepted: true, Commit: merge, Left: c.output})
				if err := st.AddStep(t.Context(), &store.StepRecord{RunID: r.ID, Seq: 1, Step: "accept", Kind: config.KindAccept, Status: "ok", Output: string(out), StartedAt: now, FinishedAt: now}); err != nil {
					t.Fatal(err)
				}
			}
			r.Status, r.FinishedAt = c.status, &now
			final := &a
			if c.status == store.StatusFailed {
				final = nil
			}
			if err := st.Finalize(t.Context(), r, nil, false, final); err != nil {
				t.Fatal(err)
			}
			if err := st.HoldAcceptance(t.Context(), r.ID, c.reason); err != nil {
				t.Fatal(err)
			}
			rows, err := operator{p: p}.work(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			got := operator{p: p}.held(rows[a.Ticket], "")
			for _, want := range c.want {
				contains(t, got, want)
			}
			if c.never != "" && strings.Contains(got, c.never) {
				t.Error(got)
			}
			if c.status == store.StatusFailed { // Mola was killed, and its delivery is still there
				r := rows[a.Ticket]
				r.giveUp = "mola inbox ack 1"
				contains(t, operator{p: p}.held(r, ""), "mola inbox ack 1 ends it, and then it may have merged its work into main on origin as 111111111111: run git pull")
			}
			shown, err := mola(t, "", "-C", dir, "show", r.ID)
			if note := "it may have merged its work into main on origin as 111111111111"; err != nil || strings.Contains(shown, note) != (c.status == store.StatusFailed) {
				t.Error(shown, err)
			}
		})
	}
}
