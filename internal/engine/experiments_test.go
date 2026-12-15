package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
)

func experimentFixture(t *testing.T) (*Engine, *config.Flow, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	repo := t.TempDir()
	gitT(t, repo, "init", "-q")
	must(t, os.Mkdir(filepath.Join(repo, "sub"), 0755))
	must(t, os.WriteFile(filepath.Join(repo, "sub", "value"), []byte("10\n"), 0644))
	gitT(t, repo, "add", "sub/value")
	gitT(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "init")
	e, fl := setupProject(t, `
agents:
  writer: {harness: edit, model: first}
harnesses:
  edit:
    command: [sh, -c, 'n=$(cat value); echo $((n + $(cat) + MOLA_BRANCH_INDEX)) > value; cat value']
`, `
steps:
  attempt:
    parallel:
      experiment: throughput
      worktree: true
      checkpoint: tracked
      workdir: `+filepath.Join(repo, "sub")+`
      agent: writer
      count: 2
      prompt: '{{ .Event.delta }}'
      select: best
      score: 'cat value; echo 999 > value'
      verify: 'test "$(cat value)" -lt 20'
`)
	return e, fl, repo
}

func TestExperimentAcrossRuns(t *testing.T) {
	e, fl, repo := experimentFixture(t)
	ctx := t.Context()
	round := func(delta int) string {
		t.Helper()
		r, _ := runFlow(t, e, fl, map[string]any{"delta": delta})
		wantSucceeded(t, r)
		return r.ID
	}
	base := strings.TrimSpace(gitT(t, repo, "rev-parse", "HEAD"))
	first, other := round(1), round(2)
	x, err := e.Store.Experiment(ctx, "throughput")
	must(t, err)
	if x.Accepted != "" || x.Score != nil {
		t.Fatal("automatically promoted a winner")
	}
	winner, err := e.Promote(ctx, first, 1)
	must(t, err)
	if winner.Attempt != first+":1:1" || winner.Parent != "" || *winner.Score != 12 {
		t.Fatalf("first: %+v", winner)
	}
	if _, err := e.Promote(ctx, other, 1); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("stale promotion: %v", err)
	}
	// Simulate restarting Mola, changing workers and moving the source HEAD.
	db, err := store.Open(filepath.Join(e.Project.Settings.StateDir, "mola.db"))
	must(t, err)
	defer db.Close()
	e.Store = db
	a := e.Project.Agents["writer"]
	a.Model = "second"
	e.Project.Agents["writer"] = a
	must(t, os.WriteFile(filepath.Join(repo, "sub", "value"), []byte("500\n"), 0644))
	gitT(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qam", "unrelated change")
	second := round(2)
	child, err := e.Promote(ctx, second, 1)
	must(t, err)
	if child.Parent != winner.Attempt || child.Base != base || *child.Score != 15 || child.AgentSHA256 == winner.AgentSHA256 || child.PromptSHA256 == winner.PromptSHA256 {
		t.Fatalf("second: %+v", child)
	}
	if data, err := os.ReadFile(filepath.Join(repo, "sub", "value")); err != nil || string(data) != "500\n" {
		t.Fatal("source checkout changed")
	}
	cs, err := e.Store.ExperimentCandidates(ctx, "throughput")
	must(t, err)
	if len(cs) != 6 || cs[1].PromotedAt == "" || cs[3].PromotedAt != "" || cs[5].PromotedAt == "" {
		t.Fatalf("history: %+v", cs)
	}
	for delta, want := range map[int]string{-3: "does not improve", 8: "verify exited"} {
		if _, err := e.Promote(ctx, round(delta), 1); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("expected %q: %v", want, err)
		}
	}
	all, err := e.Store.Experiments(ctx)
	must(t, err)
	if len(all) != 1 || all[0].Accepted != child.Attempt || *all[0].Score != 15 {
		t.Fatalf("baseline: %+v", all)
	}
	// The original generation is no longer needed to replay a cumulative patch.
	must(t, os.Remove(winner.Patch))
	next := round(1)
	third, err := e.Promote(ctx, next, 1)
	must(t, err)
	if *third.Score != 17 {
		t.Fatalf("expected 17, got %v", *third.Score)
	}
	must(t, os.WriteFile(third.Patch, []byte("tampered"), 0600))
	r, _ := runFlow(t, e, fl, nil)
	if r.Status != store.StatusFailed || !strings.Contains(r.Error, "SHA-256 mismatch") {
		t.Fatal(r)
	}
}

func TestExperimentGuards(t *testing.T) {
	e, fl, _ := experimentFixture(t)
	pa := fl.Step("attempt").Parallel
	pa.Minimize = true
	r, _ := runFlow(t, e, fl, map[string]any{"delta": -1})
	wantSucceeded(t, r)
	ctx := t.Context()
	pa.Verify = "exit 0"
	if _, err := e.Promote(ctx, r.ID, 1); err == nil || !strings.Contains(err.Error(), "definition") {
		t.Fatal(err)
	}
	changed, _ := runFlow(t, e, fl, nil)
	if !strings.Contains(changed.Error, "evaluator") {
		t.Fatal(changed)
	}
	pa.Verify = `test "$(cat value)" -lt 20`
	winner, err := e.Promote(ctx, r.ID, 1)
	must(t, err)
	if winner.Index != 0 || *winner.Score != 9 {
		t.Fatal(winner)
	}
	for i, delta := range []int{2, -1} {
		r, _ := runFlow(t, e, fl, map[string]any{"delta": delta})
		wantSucceeded(t, r)
		if i == 1 {
			cs, err := e.Store.RunCandidates(ctx, r.ID)
			must(t, err)
			must(t, os.WriteFile(cs[0].Patch, []byte("different"), 0600))
		}
		want := []string{"does not improve", "SHA-256 mismatch"}[i]
		if _, err := e.Promote(ctx, r.ID, 1); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v", want, err)
		}
	}
}

func TestNonFiniteScores(t *testing.T) {
	for _, score := range []string{"NaN", "Inf", "-Infinity"} {
		if _, err := parseScore(score); err == nil {
			t.Errorf("accepted %s", score)
		}
	}
}
