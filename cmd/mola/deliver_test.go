package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/store"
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
	if out := validated(t, dir); !strings.Contains(out, "warning: autonomy.deliver: ") {
		t.Error(out)
	}
	gitIn(t, dir, "remote", "remove", "origin")
	both("autonomy.deliver: the project has no remote origin")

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
	contains(t, status(), "run "+r.ID+": "+line+"\n")
	if err := st.HoldAcceptance(t.Context(), r.ID, "it is on parser, not on main"); err != nil {
		t.Fatal(err)
	}
	contains(t, status(), line+": it is on parser, not on main\n")
	if out := status("-json"); strings.Contains(out, "merged") {
		t.Error(out)
	}
	gitIn(t, dir, "merge", "-q", "--ff-only", commit)
	if out := status(); strings.Contains(out, line) {
		t.Error(out)
	}
}
