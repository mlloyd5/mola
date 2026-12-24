package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanupVerifiesOwnedCleanLosers(t *testing.T) {
	e, fl, _ := experimentFixture(t)
	e.Project.Settings.Workspace.Retention = "all"
	pa := fl.Step("attempt").Parallel
	pa.Experiment, pa.Verify, pa.Score = "", "", "echo $MOLA_BRANCH_INDEX"
	a := e.Project.Agents["writer"]
	a.Harness = "echo"
	e.Project.Agents["writer"] = a
	r, _ := runFlow(t, e, fl, map[string]any{"delta": 0})
	wantSucceeded(t, r)
	ctx := t.Context()
	rows, err := e.Store.RunCandidates(ctx, r.ID)
	must(t, err)
	first, last := rows[0], rows[1]
	check := func(apply bool, prefix string) {
		t.Helper()
		plan, err := e.Cleanup(ctx, r.ID, apply)
		must(t, err)
		if len(plan) != 2 || !strings.HasPrefix(plan[0].Decision, prefix) || plan[1].Decision != "keep" {
			t.Fatal(plan)
		}
	}
	check(false, "eligible")
	f := filepath.Join(first.Worktree, "after")
	must(t, os.WriteFile(f, []byte("later edits"), 0600))
	check(true, "keep")
	must(t, os.Remove(f))
	must(t, os.WriteFile(first.Patch, []byte("tampered"), 0600))
	check(true, "keep: checkpoint SHA-256")
	must(t, os.WriteFile(first.Patch, nil, 0600))
	check(true, "removed")
	check(false, "already removed")
	if _, err := os.Stat(last.Worktree); err != nil {
		t.Fatal(err)
	}
}

// Replaying a large checkpoint clones the repository, so check it only once.
func TestRetiringReplaysCheckpointOnce(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	e, fl, _ := experimentFixture(t)
	pa := fl.Step("attempt").Parallel
	pa.Experiment, pa.Verify, pa.Score = "", "", "echo $MOLA_BRANCH_INDEX"
	a := e.Project.Agents["writer"]
	a.Harness = "echo"
	e.Project.Agents["writer"] = a
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	must(t, os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho \"$1 $2\" >> '"+log+"'\nexec "+git+" \"$@\"\n"), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	r, _ := runFlow(t, e, fl, map[string]any{"delta": 0})
	wantSucceeded(t, r)
	calls, err := os.ReadFile(log)
	must(t, err)
	if clones, removed := strings.Count(string(calls), "clone "), strings.Count(string(calls), "worktree remove"); clones != 1 || removed != 1 {
		t.Fatalf("%d clones, %d removals", clones, removed)
	}
}
