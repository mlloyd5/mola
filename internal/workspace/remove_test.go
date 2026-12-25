package workspace

import (
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Git looks at the files before it removes a worktree, which can start what
// an agent added to the config that the worktree shares with its repository.
func TestRemoveRunsNothingOfTheAgents(t *testing.T) {
	for _, trap := range []string{"filter", "monitor"} {
		t.Run(trap, func(t *testing.T) {
			dir, ran := guarded(t), filepath.Join(t.TempDir(), "ran")
			w, err := (&Batch{Backend: Git}).Create(t.Context(), dir, t.TempDir(), "r", "b")
			if err != nil {
				t.Fatal(err)
			}
			touch := "touch '" + ran + "'"
			if trap == "filter" {
				run(t, dir, "config", "filter.x.clean", touch+"; cat")
				write(t, dir, ".git/info/attributes", "* filter=x\n")
				write(t, w.Root, "main.go", readFile(t, filepath.Join(w.Root, "main.go"))) // looks changed
			} else {
				traps[trap](t, dir, touch)
			}
			os.Remove(ran)
			if err := w.Remove(t.Context(), w.Base); err != nil {
				t.Error(err)
			}
			if _, err := os.Stat(ran); err == nil {
				t.Error("it ran")
			}
			if _, err := os.Stat(w.Root); err == nil {
				t.Error("still there")
			}
		})
	}
}

// The owner's filter runs until the end, also in a later process that has only
// the record. One that isn't in the record doesn't, and all that decides about
// the worktree agrees on that.
func TestRemoveKnowsTheOwnersFilters(t *testing.T) {
	for name, c := range map[string]struct {
		record  func(w *Checkout) map[string]string
		removed bool
	}{
		"recorded":             {(*Checkout).Recorded, true},
		"none was there":       {func(*Checkout) map[string]string { return map[string]string{} }, false},
		"saved by an old Mola": {func(*Checkout) map[string]string { return nil }, false},
	} {
		for _, backend := range []string{Git, Worktrunk} {
			t.Run(name+"/"+backend, func(t *testing.T) {
				t.Parallel()
				if _, err := exec.LookPath("wt"); err != nil && backend == Worktrunk {
					t.Skip("Worktrunk not installed")
				}
				dir, ran := guarded(t), filepath.Join(t.TempDir(), "ran")
				run(t, dir, "config", "filter.up.clean", "touch '"+ran+"'; tr a-z A-Z")
				write(t, dir, ".gitattributes", "*.big filter=up\n")
				write(t, dir, "x.big", "content\n")
				run(t, dir, "add", ".gitattributes", "x.big")
				run(t, dir, "commit", "-qm", "big")
				w, err := (&Batch{Backend: backend}).Create(t.Context(), dir, t.TempDir(), "r", "b")
				if err != nil {
					t.Fatal(err)
				}
				write(t, w.Root, "x.big", "content\n") // which Git has in capital letters
				os.Remove(ran)
				saved := &Checkout{Backend: backend, Repo: w.Repo, Root: w.Root, Dir: w.Dir, Branch: w.Branch, Base: w.Base, Filters: c.record(w)}
				_, dirty, err := saved.Inspect(t.Context())
				if err != nil || dirty == c.removed {
					t.Error(dirty, err)
				}
				for _, err := range []error{saved.CheckRemovable(t.Context(), w.Base), saved.Remove(t.Context(), w.Base)} {
					if c.removed && err != nil || !c.removed && (err == nil || !strings.Contains(err.Error(), "git worktree remove")) {
						t.Error(err)
					}
				}
				if _, err := os.Stat(ran); (err == nil) != c.removed {
					t.Error("ran:", err == nil)
				}
				if _, err := os.Stat(w.Root); (err == nil) == c.removed {
					t.Error("still there:", err == nil)
				}
			})
		}
	}
}

// What a before hook sets up is the owner's. What appears once an agent works
// isn't, also for another agent that starts later.
func TestTrustEndsWhenTheFirstAgentStarts(t *testing.T) {
	t.Parallel()
	dir := guarded(t)
	batch := &Batch{Backend: Git, Trust: &Trust{}}
	w, err := batch.Create(t.Context(), dir, t.TempDir(), "r", "b")
	if err != nil {
		t.Fatal(err)
	}
	has := func(keys ...string) {
		t.Helper()
		if got := slices.Sorted(maps.Keys(w.Recorded())); !slices.Equal(got, keys) {
			t.Error(got)
		}
	}
	run(t, dir, "config", "filter.hook.clean", "cat")
	batch.Trust.Begin(t.Context(), true, w.Root)
	has("filter.hook.clean")
	run(t, dir, "config", "filter.agent.clean", "cat")
	batch.Trust.Begin(t.Context(), true, w.Root)
	has("filter.hook.clean")
}

// touching is a hook that shows that it ran.
func touching(t *testing.T, dir, name, ran string) {
	t.Helper()
	write(t, dir, name, "#!/bin/sh\ntouch '"+ran+"'\n")
	if err := os.Chmod(filepath.Join(dir, name), 0o755); err != nil {
		t.Fatal(err)
	}
}

// Creating a worktree runs what the repository's config and hooks name, so
// whoever changed them after the first agent started, Mola makes none. For an
// agent with only protect, nothing else tells.
func TestNoWorktreeOfAChangedRepository(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(t *testing.T, dir, ran string)
		want   string // "" if the worktree is made
	}{
		{"nothing", func(t *testing.T, dir, _ string) { run(t, dir, "branch", "other"); write(t, dir, "main.go", "x\n") }, ""},
		{"config", func(t *testing.T, dir, ran string) { run(t, dir, "config", "core.fsmonitor", "touch "+ran) }, ".git/config. If a step"},
		{"hook", func(t *testing.T, dir, ran string) { touching(t, dir, ".git/hooks/post-checkout", ran) }, ".git/hooks/post-checkout. If a step"},
		{"attributes", func(t *testing.T, dir, _ string) { write(t, dir, ".git/info/attributes", "* text\n") }, ".git/info/attributes. If"},
		{"LFS server", func(t *testing.T, dir, _ string) { write(t, dir, ".lfsconfig", "[lfs]\n\turl = http://localhost:1\n") }, ".lfsconfig. If"},
		{"replaced", func(t *testing.T, dir, _ string) {
			remove(t, dir, ".git")
			run(t, dir, "init", "-q")
			run(t, dir, "commit", "-qm", "x", "--allow-empty")
		}, ".git/config"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ran := filepath.Join(t.TempDir(), "ran")
			batch := &Batch{Backend: Git, Trust: &Trust{}}
			project := guarded(t)
			w, err := batch.Create(t.Context(), project, t.TempDir(), "r", "b")
			if err != nil {
				t.Fatal(err)
			}
			batch.Trust.Begin(t.Context(), false, project)
			run(t, project, "config", "user.name", "before") // no agent with limits has started
			batch.Trust.Begin(t.Context(), true, project)
			c.change(t, project, ran)
			var broken *BrokenError
			_, err = batch.Create(t.Context(), project, t.TempDir(), "r", "c")
			if c.want == "" && err != nil || c.want != "" && (!errors.As(err, &broken) || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("%q: %v", c.want, err)
			}
			// A worktree of Mola's shares all that, and runs the hooks of the project.
			if _, err := batch.Create(t.Context(), w.Root, t.TempDir(), "r", "d"); (err == nil) != (c.want == "") {
				t.Error(err)
			}
			if _, err := os.Stat(ran); err == nil {
				t.Error("it ran")
			}
		})
	}
}

// A repository that nobody saw before the first agent can be the agent's.
func TestNoWorktreeOfANewRepository(t *testing.T) {
	t.Parallel()
	project := guarded(t)
	batch := &Batch{Backend: Git, Trust: &Trust{}}
	batch.Trust.Begin(t.Context(), true, project)
	clone(t, project, "dep")
	filterFiles(t, project+"/dep", "cat")
	var broken *BrokenError
	if _, err := batch.Create(t.Context(), project+"/dep", t.TempDir(), "r", "b"); !errors.As(err, &broken) || !strings.Contains(err.Error(), "for the first time") {
		t.Error(err)
	}
	ctx := batch.Trust.Begin(t.Context(), true, project+"/dep")
	c, err := findCheckout(ctx, project+"/dep")
	if err != nil {
		t.Fatal(err)
	}
	if _, off, err := c.overrides(ctx); err != nil || !off["a=b"] {
		t.Error("its filter is trusted", err)
	}
}

// Git takes some hooks from the new worktree if core.hooksPath is relative, so
// from what an agent committed.
func TestCommittedHookDoesNotRun(t *testing.T) {
	for _, backend := range []string{Git, Worktrunk} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			if _, err := exec.LookPath("wt"); err != nil && backend == Worktrunk {
				t.Skip("Worktrunk not installed")
			}
			dir, owners, agents := guarded(t), filepath.Join(t.TempDir(), "ran"), filepath.Join(t.TempDir(), "ran")
			run(t, dir, "config", "core.hooksPath", ".husky")
			touching(t, dir, ".husky/post-checkout", owners)
			run(t, dir, "add", ".husky")
			run(t, dir, "commit", "-qm", "hooks")
			batch := &Batch{Backend: backend, Trust: &Trust{}}
			w, err := batch.Create(t.Context(), dir, t.TempDir(), "r", "b")
			if err != nil {
				t.Fatal(err)
			}
			batch.Trust.Begin(t.Context(), true, w.Root, dir)
			for _, tree := range []string{dir, w.Root} {
				touching(t, tree, ".husky/post-index-change", agents)
				run(t, tree, "add", ".husky")
				run(t, tree, "commit", "-qm", "x")
				if tree == dir {
					os.Remove(filepath.Join(tree, ".husky/post-index-change"))
				}
				os.Remove(owners)
				os.Remove(agents)
				if _, err := (&Batch{Backend: backend, Trust: batch.Trust}).Create(t.Context(), tree, t.TempDir(), "r", "c"+filepath.Base(tree)); err != nil {
					t.Error(err)
				}
				if _, err := os.Stat(owners); err != nil {
					t.Error("the owner's hook didn't run")
				}
				if _, err := os.Stat(agents); err == nil {
					t.Error("the agent's hook ran")
				}
			}
		})
	}
}

// What a call commits is as good as what it leaves on disk: the next worktree
// starts from there. Any other file that it may not change is no such danger.
func TestWhichChangesStopNewWorktrees(t *testing.T) {
	commit := func(t *testing.T, dir, name string) {
		write(t, dir, name, "x\n")
		run(t, dir, "add", "-f", name)
		run(t, dir, "commit", "-qm", "x")
	}
	readOnly := func(w *Checkout) Rules {
		r := protectRules(w.Root)
		r.Frozen = []Frozen{{Dir: w.Repo, Whole: true}}
		return r
	}
	protect := func(w *Checkout) Rules { return protectRules(w.Root, "*_test.go") }
	for _, c := range []struct {
		name  string
		rules func(w *Checkout) Rules
		call  func(t *testing.T, w *Checkout)
		want  string
	}{
		{"committed hook", protect, func(t *testing.T, w *Checkout) { commit(t, w.Root, ".husky/x"); remove(t, w.Root, ".husky/x") }, "changed control files: .husky/x"},
		{"staged LFS server", protect, func(t *testing.T, w *Checkout) {
			write(t, w.Root, ".lfsconfig", "[lfs]\n")
			run(t, w.Root, "add", ".lfsconfig")
			remove(t, w.Root, ".lfsconfig")
		}, "changed control files: .lfsconfig"},
		{"protected file", protect, func(t *testing.T, w *Checkout) { commit(t, w.Root, "main_test.go") }, ""},
		{"commit in the project", readOnly, func(t *testing.T, w *Checkout) { run(t, w.Repo, "commit", "-qm", "x", "--allow-empty") }, "moved HEAD of "},
		{"file in the project", readOnly, func(t *testing.T, w *Checkout) { write(t, w.Repo, "main.go", "x\n") }, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := guarded(t)
			run(t, dir, "config", "core.hooksPath", ".husky")
			batch := &Batch{Backend: Git, Trust: &Trust{}}
			w, err := batch.Create(t.Context(), dir, t.TempDir(), "r", "b")
			if err != nil {
				t.Fatal(err)
			}
			ctx := batch.Trust.Begin(t.Context(), true, w.Root, dir)
			s, err := Take(ctx, c.rules(w))
			if err != nil {
				t.Fatal(err)
			}
			c.call(t, w)
			if found, err := s.Changes(ctx); err != nil || len(found) == 0 {
				t.Error("missed it", err)
			}
			_, err = batch.Create(t.Context(), dir, t.TempDir(), "r", "c")
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("%q: %v", c.want, err)
			}
		})
	}
}

// Worktrunk would look whether the branch is merged, which runs merge drivers.
func TestRemoveRunsNoMergeDriver(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("wt"); err != nil {
		t.Skip("Worktrunk not installed")
	}
	dir, ran := guarded(t), filepath.Join(t.TempDir(), "ran")
	w, err := (&Batch{Backend: Worktrunk}).Create(t.Context(), dir, t.TempDir(), "r", "b")
	if err != nil {
		t.Fatal(err)
	}
	for _, tree := range []string{dir, w.Root} {
		write(t, tree, "main.go", "changed in "+tree+"\n")
		run(t, tree, "commit", "-qam", "x")
	}
	run(t, dir, "config", "merge.x.driver", "touch '"+ran+"'")
	write(t, dir, ".git/info/attributes", "* merge=x\n")
	head, err := w.head(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Remove(t.Context(), head); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("it ran")
	}
	run(t, dir, "rev-parse", "--verify", w.Branch)
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
