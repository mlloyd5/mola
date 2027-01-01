package workspace

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mlloyd5/mola/internal/proc"
)

// These tests create repositories. Started by git rebase --exec or a hook,
// they would otherwise change the repository Git was working on.
func TestMain(m *testing.M) {
	proc.ClearGitRepo()
	// Whoever runs them may sign each commit, or have hooks for all repositories.
	os.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	os.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	os.Exit(m.Run())
}

func TestInheritedRepositoryIsLeftAlone(t *testing.T) {
	repo, other := repository(t), repository(t)
	before, err := command(t.Context(), other, Git, "for-each-ref")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", other)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(other, ".git", "index"))
	batch := Batch{Backend: Git}
	w, err := batch.Create(t.Context(), repo, t.TempDir(), "run", "a")
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(repo)
	if got, _ := filepath.EvalSymlinks(w.Repo); got != want {
		t.Fatalf("worktree of %s, want %s", got, want)
	}
	if after, err := command(t.Context(), other, Git, "for-each-ref"); err != nil || after != before {
		t.Fatalf("the inherited repository changed: %q, was %q (%v)", after, before, err)
	}
}
