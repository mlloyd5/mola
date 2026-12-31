package workspace

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Only what is certainly in a worktree of its own can be left behind.
func TestChangesInsideAWorktree(t *testing.T) {
	for _, c := range []struct {
		name string
		call func(t *testing.T, dir, tree, lib, own string)
		want string // "" unless every change is inside
	}{
		{"protected and control", func(t *testing.T, dir, tree, lib, own string) {
			write(t, tree, "main_test.go", "no\n")
			write(t, tree, "flows/new.yaml", "no\n")
		}, "flows/new.yaml, main_test.go"},
		{"committed", func(t *testing.T, dir, tree, lib, own string) {
			write(t, tree, "main_test.go", "no\n")
			run(t, tree, "commit", "-qam", "no")
		}, "main_test.go"},
		{"the other repository", func(t *testing.T, dir, tree, lib, own string) {
			write(t, tree, "main_test.go", "no\n")
			write(t, lib, "a_test.go", "no\n")
		}, "a_test.go, main_test.go"},
		{"nothing", func(t *testing.T, dir, tree, lib, own string) { write(t, tree, "main.go", "fine\n") }, ""},
		{"the project's checkout", func(t *testing.T, dir, tree, lib, own string) {
			write(t, tree, "main_test.go", "no\n")
			write(t, dir, "main.go", "no\n")
		}, ""},
		{"only the project's checkout", func(t *testing.T, dir, tree, lib, own string) { write(t, dir, "main_test.go", "no\n") }, ""},
		{"a commit in the project's checkout", func(t *testing.T, dir, tree, lib, own string) {
			write(t, tree, "main_test.go", "no\n")
			run(t, dir, "commit", "-q", "--allow-empty", "-m", "x")
		}, ""},
		{"shared Git config", func(t *testing.T, dir, tree, lib, own string) {
			write(t, tree, "main_test.go", "no\n")
			run(t, tree, "config", "alias.x", "status")
		}, ""},
		{"where the hooks are", func(t *testing.T, dir, tree, lib, own string) { run(t, tree, "config", "core.hooksPath", "own") }, ""},
		{"a shared hook", func(t *testing.T, dir, tree, lib, own string) {
			write(t, tree, "main_test.go", "no\n")
			write(t, dir, ".git/hooks/post-commit", "x")
		}, ""},
		{"the owner's settings", func(t *testing.T, dir, tree, lib, own string) {
			write(t, tree, "main_test.go", "no\n")
			write(t, own, "settings.yaml", "x")
		}, ""},
		{"a file behind a link", func(t *testing.T, dir, tree, lib, own string) { write(t, tree, "linked/check.sh", "no\n") }, ""},
		{"a link that is a directory now", func(t *testing.T, dir, tree, lib, own string) {
			write(t, tree, "linked/check.sh", "no\n")
			if err := os.Remove(filepath.Join(tree, "linked")); err != nil {
				t.Fatal(err)
			}
			write(t, tree, "linked/check.sh", "new\n")
		}, ""},
		{"the owner's settings behind a new link", func(t *testing.T, dir, tree, lib, own string) {
			if err := os.Rename(own, own+".old"); err != nil {
				t.Fatal(err)
			}
			write(t, tree, "cfg/settings.yaml", "x")
			link(t, filepath.Join(tree, "cfg"), filepath.Dir(own), filepath.Base(own))
		}, ""},
		{"which repository it is", func(t *testing.T, dir, tree, lib, own string) {
			write(t, tree, ".git", "gitdir: "+filepath.Join(dir, ".git", "worktrees", "a")+"/\n")
		}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir, own := guarded(t), t.TempDir()
			outside := t.TempDir()
			write(t, outside, "check.sh", "yes\n")
			link(t, outside, dir, "linked")
			write(t, dir, ".gitignore", ".mola/\n")
			run(t, dir, "add", ".")
			run(t, dir, "commit", "-qm", "link")
			state := filepath.Join(dir, ".mola")
			tree, lib := filepath.Join(state, "a"), filepath.Join(state, "a.lib")
			run(t, dir, "worktree", "add", "-q", "-b", "mola/r/a", tree)
			other := repository(t)
			write(t, other, "a_test.go", "t\n")
			run(t, other, "add", ".")
			run(t, other, "commit", "-qm", "test")
			run(t, other, "worktree", "add", "-q", "-b", "mola/r/lib", lib)
			s, err := Take(t.Context(), Rules{Project: dir, Workdir: tree, State: state, Write: []string{tree, lib}, Control: []string{"mola.yaml", "flows", "linked/check.sh"},
				Files: []string{filepath.Join(own, "settings.yaml")}, Protect: []string{"**/*_test.go"}, Frozen: []Frozen{{Dir: dir, Whole: true}}})
			if err != nil {
				t.Fatal(err)
			}
			c.call(t, dir, tree, lib, own)
			all, inside, err := s.ChangesIn(t.Context(), []string{tree, lib})
			if err != nil || len(all) == 0 != (c.name == "nothing") {
				t.Fatal(all, err)
			}
			if got := strings.Join(inside, ", "); got != c.want {
				t.Errorf("got %q, want %q (%v)", got, c.want, all)
			}
			// Without a worktree to leave behind, nothing is inside.
			if again, inside, err := s.ChangesIn(t.Context(), nil); err != nil || len(inside) != 0 || !slices.Equal(again, all) {
				t.Error(again, inside, err)
			}
		})
	}
}

// Mola can't compare a project outside Git, so it can't be sure.
func TestNothingIsInsideWithoutAComparison(t *testing.T) {
	project, repo := t.TempDir(), guarded(t)
	tree := filepath.Join(project, ".mola", "a")
	run(t, repo, "worktree", "add", "-q", "-b", "mola/r/a", tree)
	s, err := Take(t.Context(), Rules{Project: project, Workdir: tree, State: filepath.Join(project, ".mola"), Write: []string{tree}, Protect: []string{"*_test.go"}, Frozen: []Frozen{{Dir: project, Whole: true}}})
	if err != nil {
		t.Fatal(err)
	}
	write(t, tree, "main_test.go", "no\n")
	if all, inside, err := s.ChangesIn(t.Context(), []string{tree}); err != nil || len(all) != 1 || inside != nil {
		t.Fatal(all, inside, err)
	}
}

// A comparison that failed halfway may have missed something outside.
func TestNothingIsInsideAfterAFailedComparison(t *testing.T) {
	dir := guarded(t)
	tree := filepath.Join(dir, ".mola", "a")
	run(t, dir, "worktree", "add", "-q", "-b", "mola/r/a", tree)
	s, err := Take(t.Context(), Rules{Project: dir, Workdir: tree, State: filepath.Join(dir, ".mola"), Write: []string{tree}, Control: []string{"mola.yaml"}, Protect: []string{"*_test.go"}, Frozen: []Frozen{{Dir: dir, Whole: true}}})
	if err != nil {
		t.Fatal(err)
	}
	write(t, tree, "mola.yaml", "no\n")
	write(t, dir, ".git/index", "broken")
	if all, inside, err := s.ChangesIn(t.Context(), []string{tree}); err == nil || len(all) == 0 || inside != nil {
		t.Fatal(all, inside, err)
	}
}
