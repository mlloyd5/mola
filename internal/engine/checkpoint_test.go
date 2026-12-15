package engine

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckpointBeforeScore(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	repo := t.TempDir()
	gitT(t, repo, "init", "-q")
	must(t, os.WriteFile(filepath.Join(repo, "data"), []byte("base\n"), 0644))
	gitT(t, repo, "add", "data")
	gitT(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "initial")
	e, fl := setupProject(t, `
agents:
  writer: {harness: script}
harnesses:
  script:
    command:
      - sh
      - -c
      - |
        cat >/dev/null
        echo candidate > data
        printf 'binary\000value' > new
        if test "$MOLA_BRANCH_INDEX" = 0; then git add new; fi
`, `
steps:
  compete:
    parallel:
      count: 2
      worktree: true
      checkpoint: tracked
      workdir: `+repo+`
      agent: writer
      prompt: edit
      select: best
      score: 'echo evaluator > data; echo 1'
`)
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	cs, err := e.Store.RunCandidates(t.Context(), r.ID)
	must(t, err)
	if len(cs) != 2 || !cs[0].Winner || cs[0].Patch == "" || cs[1].Patch != "" || !strings.Contains(cs[1].Error, "untracked") || cs[1].Score != nil {
		t.Fatalf("candidates: %+v", cs)
	}
	patch, err := os.ReadFile(cs[0].Patch)
	must(t, err)
	if fmt.Sprintf("%x", sha256.Sum256(patch)) != cs[0].PatchSHA256 {
		t.Fatal("patch hash mismatch")
	}
	if info, err := os.Stat(cs[0].Patch); err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatal("patch must be private")
	}
	if got, err := os.ReadFile(filepath.Join(cs[1].Worktree, "new")); err != nil || string(got) != "binary\x00value" {
		t.Fatal("untracked edits lost")
	}
	restore := filepath.Join(t.TempDir(), "restore")
	gitT(t, repo, "worktree", "add", "--detach", restore, cs[0].Base)
	gitT(t, restore, "apply", "--index", cs[0].Patch)
	for file, want := range map[string]string{"data": "candidate\n", "new": "binary\x00value"} {
		got, err := os.ReadFile(filepath.Join(restore, file))
		must(t, err)
		if string(got) != want {
			t.Fatalf("%s: got %q want %q", file, got, want)
		}
	}
}
