package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func repository(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "sub", ".gitignore"), []byte("cache\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-qm", "init"}} {
		if _, err := command(t.Context(), repo, Git, args...); err != nil {
			t.Fatal(err)
		}
	}
	return repo
}

func TestPinnedBaseAndSafeRemoval(t *testing.T) {
	repo, run := repository(t), t.TempDir()
	ctx := t.Context()
	batch := Batch{Backend: Git}
	create := func(name string) *Checkout {
		w, err := batch.Create(ctx, filepath.Join(repo, "sub"), run, "run", name)
		if err != nil {
			t.Fatal(err)
		}
		if w.Dir != filepath.Join(w.Root, "sub") {
			t.Fatalf("lost workdir: %s", w.Dir)
		}
		return w
	}
	a := create("a")
	if _, err := command(ctx, repo, Git, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--allow-empty", "-qm", "move"); err != nil {
		t.Fatal(err)
	}
	b := create("b")
	if a.Base != b.Base {
		t.Fatal("batch followed moving HEAD")
	}
	cache := filepath.Join(a.Dir, "cache")
	if err := os.WriteFile(cache, []byte("keep"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := a.Remove(ctx, a.Base); err == nil {
		t.Fatal("removed ignored file")
	}
	if _, err := os.Stat(cache); err != nil {
		t.Fatal(err)
	}
	if err := b.Remove(ctx, "stale"); err == nil {
		t.Fatal("removed changed HEAD")
	}
	if _, err := command(ctx, b.Root, Git, "checkout", "--detach", "-q"); err != nil {
		t.Fatal(err)
	}
	if err := b.Remove(ctx, b.Base); err == nil {
		t.Fatal("removed detached checkout")
	}
}

func TestWorktrunkContract(t *testing.T) {
	repo, run, bin := repository(t), t.TempDir(), t.TempDir()
	// Exercise Git verification and lifecycle with a local stand-in for wt.
	const stub = `#!/bin/sh
set -eu
case "$1" in
  switch)
    test "$#" -eq 9 && test "$2" = --create && test "$4" = --base && test "$6" = --path &&
      test "$8" = --no-cd && test "$9" = --no-hooks || exit 20
    exec git worktree add -b "$3" "$7" "$5"
    ;;
  remove)
    test "$#" -eq 5 && test "$2" = --no-delete-branch && test "$3" = --foreground &&
      test "$4" = --no-hooks || exit 21
    exec git worktree remove "$5"
    ;;
  *) exit 22 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "wt"), []byte(stub), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	checkWorktrunk(t, repo, run)
}

func TestInstalledWorktrunk(t *testing.T) {
	if _, err := exec.LookPath("wt"); err != nil {
		t.Skip("wt not installed")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("XDG_CACHE_HOME", home)
	t.Setenv("XDG_STATE_HOME", home)
	repo := repository(t)
	checkWorktrunk(t, repo, t.TempDir())
	w := Checkout{Backend: Worktrunk, Repo: repo, Branch: "mola/run/a"}
	if err := w.ProjectSummary(t.Context(), "run:1:0 winner 7"); err != nil {
		t.Fatal(err)
	}
	got, err := command(t.Context(), repo, "wt", "config", "state", "vars", "get", "mola", "--branch", w.Branch)
	if err != nil || got != "run:1:0 winner 7" {
		t.Fatal(got, err)
	}
}

func checkWorktrunk(t *testing.T, repo, run string) {
	t.Helper()
	batch := Batch{Backend: Worktrunk}
	ctx := t.Context()
	w, err := batch.Create(ctx, repo, filepath.Join(run, "with space"), "run", "a")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Remove(ctx, w.Base); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(w.Root); !os.IsNotExist(err) {
		t.Fatalf("worktree not removed: %v", err)
	}
	if head, err := command(ctx, repo, Git, "rev-parse", "--verify", w.Branch); err != nil || head != w.Base {
		t.Fatalf("branch missing: %v", err)
	}
}
