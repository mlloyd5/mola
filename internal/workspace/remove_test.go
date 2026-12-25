package workspace

import (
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
	batch.Trust.Begin(t.Context(), w.Root)
	has("filter.hook.clean")
	run(t, dir, "config", "filter.agent.clean", "cat")
	batch.Trust.Begin(t.Context(), w.Root)
	has("filter.hook.clean")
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
