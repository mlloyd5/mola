package engine

import (
	"os"
	"path/filepath"
	"testing"
)

// Simulated text-only CLIs, same prompt/model/commit and no tools. This is
// a test of comparability and accounting, not a model quality benchmark.
func TestHarnessHoldout(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	const stub = `#!/bin/sh
set -eu
test "$(cat)" = "answer with four"
test "$(cat seed)" = "same checkout"
test "$DO_NOT_TRACK" = 1
`
	must(t, os.WriteFile(filepath.Join(bin, "pi"), []byte(stub+`
test "$*" = "--mode json --no-session --model local/test --no-tools"
echo '{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"four"}],"usage":{"input":3,"output":1,"cost":{"total":0}}}}'
`), 0700))
	must(t, os.WriteFile(filepath.Join(bin, "opencode"), []byte(stub+`
test "$*" = "run --standalone --format json --model local/test --agent plan"
echo '{"type":"text","part":{"text":"four"}}'
echo '{"type":"step_finish","part":{"reason":"stop","tokens":{"input":3,"output":1}}}'
`), 0700))
	e, fl := setupProject(t, `
agents:
 pi-text: {harness: pi, model: local/test, args: [--no-tools]}
 oc-text: {harness: opencode, model: local/test, args: [--agent, plan]}
 a: {pool: [pi-text], reward: winner}
 b: {pool: [oc-text], reward: winner}
`, `
task_class: text
constraints: [no tools]
holdout: true
steps:
 compare:
  parallel:
   worktree: true
   branches: [{agent: a}, {agent: b}]
   prompt: answer with four
   select: best
   score: 'test "$(cat "$MOLA_BRANCH_OUTPUT_FILE")" = four && echo 1'
`)
	repo := e.Project.Dir
	gitT(t, repo, "init", "-q")
	must(t, os.WriteFile(filepath.Join(repo, "seed"), []byte("same checkout"), 0600))
	gitT(t, repo, "add", "seed")
	gitT(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "seed")
	ctx := t.Context()
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	cs, err := e.Store.RunCandidates(ctx, r.ID)
	must(t, err)
	if len(cs) != 2 || !cs[0].Winner || cs[0].Base != cs[1].Base || cs[0].Base == "" || *cs[1].Score != 1 {
		t.Fatal(cs)
	}
	calls, err := e.Store.Invocations(ctx, r.ID)
	must(t, err)
	if len(calls) != 2 || calls[0].PromptHash != calls[1].PromptHash {
		t.Fatal(calls)
	}
	for _, c := range calls {
		if c.Outcome != "ok" || c.Started == "" || c.Finished == "" || c.Model != "local/test" || c.Input != 3 || c.Output != 1 || c.Known != (c.Harness == "pi") {
			t.Fatal(c)
		}
	}
	for _, pool := range []string{"a", "b"} {
		_, s, err := e.PoolStats(ctx, pool)
		must(t, err)
		if s[0].Pulls != 0 || s[0].Pending != 0 {
			t.Fatal("trained on holdout", s)
		}
	}
	saved, err := e.Store.LookupRun(ctx, r.ID)
	must(t, err)
	if !saved.Profile.Holdout || saved.Profile.TaskClass != "text" || saved.Profile.Constraints[0] != "no tools" {
		t.Fatal(saved)
	}
}
