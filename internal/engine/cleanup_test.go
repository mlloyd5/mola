package engine

import (
	"os"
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
