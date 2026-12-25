package workspace

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Git looks at the files before it removes a worktree, which can start what
// an agent added to the config that the worktree shares with its repository.
func TestRemoveRunsNothingOfTheAgents(t *testing.T) {
	for _, trap := range []string{"filter", "monitor"} {
		t.Run(trap, func(t *testing.T) {
			dir, ran := guarded(t), filepath.Join(t.TempDir(), "ran")
			w := beforeLimits(t, dir)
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
	if _, err := batch.Create(t.Context(), w.Root, t.TempDir(), "r", "c"); err != nil {
		t.Error(err)
	}
	has("filter.hook.clean")
}

// beforeLimits is a worktree from just before the first agent with limits.
func beforeLimits(t *testing.T, dir string) *Checkout {
	t.Helper()
	trust := &Trust{}
	w, err := (&Batch{Backend: Git, Trust: trust}).Create(t.Context(), dir, t.TempDir(), "r", "b")
	if err != nil {
		t.Fatal(err)
	}
	trust.Begin(t.Context(), true, dir, w.Root)
	return w
}

// touching is a hook that shows that it ran.
func touching(t *testing.T, dir, name, ran string) {
	t.Helper()
	write(t, dir, name, "#!/bin/sh\ntouch '"+ran+"'\n")
	if err := os.Chmod(filepath.Join(dir, name), 0o755); err != nil {
		t.Fatal(err)
	}
}

// withLimits runs do for both backends, in a repository with what set has done
// before an agent with limits started. create makes a worktree after that.
func withLimits(t *testing.T, set func(dir string), do func(t *testing.T, dir string, create func(from string) (*Checkout, error))) {
	for _, backend := range []string{Git, Worktrunk} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			if _, err := exec.LookPath("wt"); err != nil && backend == Worktrunk {
				t.Skip("Worktrunk not installed")
			}
			dir, trust := guarded(t), &Trust{}
			if set != nil {
				set(dir)
			}
			create := func(from string) (*Checkout, error) {
				return (&Batch{Backend: backend, Trust: trust}).Create(t.Context(), from, t.TempDir(), "r", fmt.Sprint(time.Now().UnixNano()))
			}
			trust.Begin(t.Context(), true, dir)
			do(t, dir, create)
		})
	}
}

// onlyInWorktrees includes a file with this config, but not in the checkout itself.
func onlyInWorktrees(t *testing.T, dir, config string) {
	t.Helper()
	write(t, dir, "ci.gitconfig", config)
	run(t, dir, "config", "includeIf.gitdir:**/worktrees/**.path", "../ci.gitconfig")
}

// Whatever way an agent finds to plant a hook, creating a worktree doesn't run it.
func TestNewWorktreeRunsNoHook(t *testing.T) {
	commit := func(t *testing.T, dir, path string) {
		run(t, dir, "add", "-f", path)
		run(t, dir, "commit", "-qm", "x")
	}
	for name, c := range map[string]struct {
		before func(dir string)
		plant  func(t *testing.T, dir, hook, ran string) (from string)
	}{
		"on disk": {nil, func(t *testing.T, dir, hook, ran string) string {
			touching(t, dir, ".git/hooks/"+hook, ran)
			return dir
		}},
		"config": {nil, func(t *testing.T, dir, hook, ran string) string {
			touching(t, dir, "h/"+hook, ran)
			run(t, dir, "config", "core.hooksPath", dir+"/h")
			return dir
		}},
		"commit": {func(dir string) { run(t, dir, "config", "core.hooksPath", ".githooks") }, func(t *testing.T, dir, hook, ran string) string {
			touching(t, dir, ".githooks/"+hook, ran)
			commit(t, dir, ".githooks")
			return dir
		}},
		"commit, by an include for worktrees": {func(dir string) {
			onlyInWorktrees(t, dir, "[core]\n\thooksPath = .githooks\n")
		}, func(t *testing.T, dir, hook, ran string) string {
			touching(t, dir, ".githooks/"+hook, ran)
			commit(t, dir, ".githooks")
			return dir
		}},
		"new include": {func(dir string) { onlyInWorktrees(t, dir, "") }, func(t *testing.T, dir, hook, ran string) string {
			touching(t, dir, "h/"+hook, ran)
			write(t, dir, "ci.gitconfig", "[core]\n\thooksPath = "+dir+"/h\n")
			return dir
		}},
		"husky": {func(dir string) { husky(t, dir, "h") }, func(t *testing.T, dir, hook, ran string) string {
			touching(t, dir, ".husky/"+hook, ran)
			write(t, dir, ".husky/_/"+hook, "#!/bin/sh\nexec "+dir+"/.husky/"+hook+"\n")
			if err := os.Chmod(dir+"/.husky/_/"+hook, 0o755); err != nil {
				t.Fatal(err)
			}
			commit(t, dir, ".husky/_")
			return dir
		}},
		"new repository": {nil, func(t *testing.T, dir, hook, ran string) string {
			if _, err := os.Stat(dir + "/dep"); err != nil {
				clone(t, dir, "dep")
			}
			touching(t, dir, "dep/.git/hooks/"+hook, ran)
			return dir + "/dep"
		}},
	} {
		t.Run(name, func(t *testing.T) {
			withLimits(t, c.before, func(t *testing.T, dir string, create func(string) (*Checkout, error)) {
				ran := filepath.Join(t.TempDir(), "ran")
				var from string
				for _, hook := range []string{"post-checkout", "post-index-change", "reference-transaction"} {
					from = c.plant(t, dir, hook, ran)
				}
				os.Remove(ran) // committing them ran some
				w, err := create(from)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := create(w.Root); err != nil {
					t.Error(err)
				}
				if _, err := os.Stat(ran); err == nil {
					t.Error("it ran")
				}
				// It would have run otherwise.
				if _, err := (&Batch{Backend: Git}).Create(t.Context(), from, t.TempDir(), "r", "x"); err != nil {
					t.Error(err)
				}
				if _, err := os.Stat(ran); err != nil {
					t.Error("this shows nothing:", err)
				}
			})
		})
	}
}

// Nor a file monitor or a filter. It fails if a file needs that.
func TestNewWorktreeRunsNoNewFilter(t *testing.T) {
	needed := func(dir string) { write(t, dir, ".git/info/attributes", "* filter=x\n") }
	owners := func(dir string) {
		needed(dir)
		run(t, dir, "config", "filter.x.smudge", "tr a-z A-Z")
	}
	set := func(key string) func(dir, program string) {
		return func(dir, program string) { run(t, dir, "config", key, program) }
	}
	hidden := func(program string) string { return "[filter \"x\"]\n\tsmudge = " + program + "\n" }
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	byName := func(dir, program string) {
		write(t, dir, ".git/x.inc", hidden(program))
		up := strings.Repeat("/..", strings.Count(realPath(me.HomeDir), "/"))
		run(t, dir, "config", "includeIf.onbranch:mola/**.path", "~"+me.Username+up+realPath(dir)+"/.git/x.inc")
	}
	for name, c := range map[string]struct {
		before func(dir string)
		plant  func(dir, program string)
		want   string // in main.go, or "" for an error
	}{
		"monitor":     {nil, set("core.fsmonitor"), "m\n"},
		"not needed":  {nil, set("filter.x.smudge"), "m\n"},
		"only clean":  {needed, set("filter.x.clean"), "m\n"},
		"new":         {needed, set("filter.x.smudge"), ""},
		"new process": {needed, set("filter.x.process"), ""},
		"new include": {func(dir string) { needed(dir); onlyInWorktrees(t, dir, "") }, func(dir, program string) {
			write(t, dir, "ci.gitconfig", "[filter \"x\"]\n\tsmudge = "+program+"\n")
		}, ""},
		"known":   {owners, func(_, _ string) {}, "M\n"},
		"changed": {owners, set("filter.x.smudge"), ""},
		"removed": {owners, func(dir, _ string) { run(t, dir, "config", "--unset", "filter.x.smudge") }, ""},
		"no longer required": {func(dir string) {
			owners(dir)
			run(t, dir, "config", "filter.x.required", "true")
		}, func(dir, _ string) { run(t, dir, "config", "filter.x.required", "false") }, ""},
		"in the config of a worktree": {needed, func(dir, program string) {
			run(t, dir, "config", "extensions.worktreeConfig", "true")
			write(t, dir, ".git/config.worktree", "[include]\n\tpath = ../x.inc\n") // copied to .git/worktrees/x
			write(t, dir, ".git/worktrees/x.inc", hidden(program))
		}, ""},
		"through a link": {needed, func(dir, program string) {
			write(t, dir, ".git/d/x.inc", hidden(program))
			write(t, dir, ".git/d/e/f", "")
			link(t, dir+"/.git/d/e", dir, ".git/l")
			run(t, dir, "config", "includeIf.onbranch:mola/**.path", "l/../x.inc")
		}, ""},
		"by the name of a user": {needed, byName, ""},
		"known, by the name of a user": {func(dir string) {
			needed(dir)
			byName(dir, "tr a-z A-Z")
		}, func(_, _ string) {}, "M\n"},
		"known, for another branch": {func(dir string) {
			needed(dir)
			write(t, dir, ".git/x.inc", hidden("tr a-z A-Z"))
			run(t, dir, "config", "includeIf.onbranch:release/**.path", "x.inc")
		}, func(_, _ string) {}, "m\n"},
		"known, only for the project's branch": {func(dir string) {
			needed(dir)
			write(t, dir, ".git/x.inc", hidden("tr a-z A-Z"))
			run(t, dir, "config", "includeIf.onbranch:main.path", "x.inc")
		}, func(_, _ string) {}, "m\n"},
		"left out of the checkout": {func(dir string) {
			write(t, dir, ".git/info/attributes", "*.go filter=x\n")
			run(t, dir, "sparse-checkout", "set", "--no-cone", "/flows", "!/main.go")
		}, set("filter.x.smudge"), "-"},
		"no longer left out": {func(dir string) {
			needed(dir)
			run(t, dir, "sparse-checkout", "set", "--no-cone", "/flows")
			run(t, dir, "sparse-checkout", "disable")
		}, set("filter.x.smudge"), ""},
		"line ends that Git would change": {func(dir string) {
			needed(dir)
			write(t, dir, "main.go", "m\r\n")
			run(t, dir, "commit", "-qam", "CRLF")
			write(t, dir, ".gitattributes", "*.go text\n")
			run(t, dir, "add", ".gitattributes")
			run(t, dir, "commit", "-qm", "attributes")
		}, set("filter.x.smudge"), ""},
		"known, by an include for worktrees": {func(dir string) {
			needed(dir)
			onlyInWorktrees(t, dir, "[filter \"x\"]\n\tsmudge = tr a-z A-Z\n")
		}, func(_, _ string) {}, "M\n"},
	} {
		t.Run(name, func(t *testing.T) {
			withLimits(t, c.before, func(t *testing.T, dir string, create func(string) (*Checkout, error)) {
				ran := filepath.Join(t.TempDir(), "ran")
				touching(t, filepath.Dir(ran), "program", ran)
				c.plant(dir, filepath.Dir(ran)+"/program")
				os.Remove(ran)
				w, err := create(dir)
				if c.want != "" && err != nil || c.want == "" && (err == nil || !strings.Contains(err.Error(), "needs the Git filter x, which is turned off") || !strings.Contains(err.Error(), "repos: in mola.yaml")) {
					t.Fatal(err)
				}
				if c.want == "-" {
					if _, err := os.Stat(w.Root + "/main.go"); err == nil {
						t.Error("the file is there")
					}
				} else if err == nil && readFile(t, w.Root+"/main.go") != c.want {
					t.Error(readFile(t, w.Root+"/main.go"))
				}
				if list, err := command(t.Context(), dir, Git, "worktree", "list"); err != nil || c.want == "" && strings.Contains(list, "\n") {
					t.Error("one is left:", list, err)
				}
				if _, err := os.Stat(ran); err == nil {
					t.Error("it ran")
				}
			})
		})
	}
}

// The patch of an earlier round can bring files that need a filter as well.
func TestAppliedPatchRunsNoNewFilter(t *testing.T) {
	withLimits(t, nil, func(t *testing.T, dir string, create func(string) (*Checkout, error)) {
		ran := filepath.Join(t.TempDir(), "ran")
		run(t, dir, "config", "filter.x.smudge", "touch '"+ran+"'; cat")
		for name, fine := range map[string]bool{"a.txt": true, "a.big": false} {
			w, err := create(dir)
			if err != nil {
				t.Fatal(err)
			}
			patch := "diff --git a/.gitattributes b/.gitattributes\nnew file mode 100644\n--- /dev/null\n+++ b/.gitattributes\n@@ -0,0 +1 @@\n+*.big filter=x\n" +
				"diff --git a/" + name + " b/" + name + "\nnew file mode 100644\n--- /dev/null\n+++ b/" + name + "\n@@ -0,0 +1 @@\n+x\n"
			if err := w.Apply(t.Context(), []byte(patch)); (err == nil) != fine || !fine && !strings.Contains(err.Error(), "a.big needs the Git filter x") {
				t.Error(name, err)
			}
			if _, err := os.Stat(w.Root); (err == nil) != fine {
				t.Error(name, "there:", err == nil)
			}
		}
		if _, err := os.Stat(ran); err == nil {
			t.Error("it ran")
		}
	})
}

// A patch can bring a filter's rule together with the first files for it.
func TestAppliedPatchUsesTheFilterItBrings(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "config"))
	run(t, t.TempDir(), "config", "--global", "filter.up.clean", "tr A-Z a-z")
	run(t, t.TempDir(), "config", "--global", "filter.up.smudge", "tr a-z A-Z")
	dir := guarded(t)
	write(t, dir, "old.big", "old\n")
	write(t, dir, "out/old.big", "old\n")
	write(t, dir, "gone.txt", "x\n")
	run(t, dir, "add", ".")
	run(t, dir, "commit", "-qm", "before")
	src, err := Resolve(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	made := func(trust *Trust) *Checkout {
		t.Helper()
		w, err := (&Batch{Backend: Git, Trust: trust}).Create(t.Context(), dir, t.TempDir(), "r", fmt.Sprint(time.Now().UnixNano()))
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	w := made(&Trust{})
	write(t, w.Root, ".gitattributes", "*.big filter=up\n")
	for _, name := range []string{"new.big", "old.big", "out/new.big", "out/old.big"} {
		write(t, w.Root, name, "NEW\n")
	}
	remove(t, w.Root, "gone.txt")
	run(t, w.Root, "add", ".")
	diff, err := command(t.Context(), w.Root, Git, "diff", "--cached", "--binary", src.Commit)
	if err != nil {
		t.Fatal(err)
	}
	patch := []byte(diff + "\n")
	for _, limited := range []bool{false, true} {
		for _, sparse := range []bool{false, true} {
			trust := &Trust{}
			trust.Begin(t.Context(), limited, dir)
			w := made(trust)
			if sparse {
				run(t, w.Root, "sparse-checkout", "set", "deep")
			}
			if err := w.Apply(t.Context(), patch); err != nil {
				t.Fatal(limited, sparse, err)
			}
			for _, name := range []string{"new.big", "old.big", "out/new.big", "out/old.big"} {
				if got := readFile(t, filepath.Join(w.Root, name)); got != "NEW\n" {
					t.Errorf("limited %t, sparse %t: %s is %q", limited, sparse, name, got)
				}
			}
			if _, err := os.Stat(filepath.Join(w.Root, "gone.txt")); err == nil {
				t.Error("a file is still there")
			}
			if got, err := command(t.Context(), w.Root, Git, "diff", "--cached", "--binary", src.Commit); err != nil || got != diff {
				t.Errorf("%v: staged %s", err, got)
			}
			if got, err := command(t.Context(), w.Root, Git, "diff"); err != nil || got != "" {
				t.Errorf("%v: not staged: %s", err, got)
			}
		}
	}
	if err := src.Verify(t.Context(), patch, "test NEW = \"$(cat new.big)\"", time.Minute); err != nil {
		t.Error(err)
	}
}

// Whoever changes the config just then may have got a filter to run.
func TestConfigThatChangesUnderANewWorktree(t *testing.T) {
	t.Parallel()
	dir := guarded(t)
	w := beforeLimits(t, dir)
	err := w.fill(t.Context(), nil, func([]string) error {
		run(t, dir, "config", "filter.x.smudge", "cat")
		return nil
	})
	if _, there := os.Stat(w.Root); err == nil || !strings.Contains(err.Error(), "config changed") || there == nil {
		t.Error(err, there)
	}
}

// With LFS, a file is as Git alone would make it, or there is no worktree. It is
// never the pointer that Git has.
func TestNewWorktreeHasNoPointers(t *testing.T) {
	if _, err := exec.LookPath("git-lfs"); err != nil {
		t.Skip("git-lfs not installed")
	}
	const skip = "[filter \"lfs\"]\n\tsmudge = git-lfs smudge --skip -- %f\n\tprocess = git-lfs filter-process --skip\n"
	type begin func(limited bool, dirs ...string)
	include := func(config string) func(dir string, begin begin) {
		return func(dir string, begin begin) {
			write(t, dir, ".git/ci.inc", config)
			run(t, dir, "config", "includeIf.onbranch:ci/**.path", "ci.inc")
			begin(true, dir)
		}
	}
	for name, c := range map[string]struct {
		global string // how LFS is set up for all repositories
		set    func(dir string, begin begin)
		real   bool // or an error
	}{
		"include for another branch":        {"--force", include(skip), true},
		"include that leaves out all files": {"--force", include("[lfs]\n\tfetchexclude = *\n"), true},
		"another checkout": {"--force", func(dir string, begin begin) {
			docs := filepath.Join(t.TempDir(), "docs")
			run(t, dir, "config", "extensions.worktreeConfig", "true")
			run(t, dir, "worktree", "add", "-q", "-b", "docs", docs)
			run(t, docs, "lfs", "install", "--worktree", "--skip-smudge")
			begin(true, dir, docs)
		}, true},
		"removed before the agent": {"--force", func(dir string, begin begin) {
			run(t, dir, "config", "lfs.fetchexclude", "*")
			begin(false, dir)
			run(t, dir, "config", "--unset", "lfs.fetchexclude")
			begin(true, dir)
		}, true},
		"repository that is known late": {"--skip-smudge", func(dir string, begin begin) {
			run(t, dir, "lfs", "install", "--local")
			begin(true)
		}, false},
		"set up during the run": {"--skip-smudge", func(dir string, begin begin) {
			begin(true, dir)
			run(t, dir, "lfs", "install", "--local")
		}, false},
		"changed during the run": {"", func(dir string, begin begin) {
			run(t, dir, "lfs", "install", "--local", "--skip-smudge")
			begin(true, dir)
			run(t, dir, "lfs", "install", "--local", "--force")
		}, false},
		"only this repository's own was removed": {"--skip-smudge", func(dir string, begin begin) {
			run(t, dir, "lfs", "install", "--local")
			begin(true, dir)
			run(t, dir, "lfs", "uninstall", "--local")
		}, false},
		"what an include has for another branch": {"--force", func(dir string, begin begin) {
			include(skip)(dir, begin)
			run(t, dir, "config", "filter.lfs.smudge", "git-lfs smudge --skip -- %f")
			run(t, dir, "config", "filter.lfs.process", "git-lfs filter-process --skip")
		}, false},
		"include for another branch, now for all": {"--force", func(dir string, begin begin) {
			include("[lfs]\n\tfetchexclude = *\n")(dir, begin)
			run(t, dir, "config", "include.path", "ci.inc")
		}, true},
		"attributes of another tree": {"--force", func(dir string, begin begin) {
			begin(true, dir)
			run(t, dir, "config", "attr.tree", "4b825dc642cb6eb9a060e54bf8d69288fbee4904") // the empty one
		}, true},
		"set up for all repositories during the run": {"", func(dir string, begin begin) {
			begin(true, dir)
			run(t, dir, "lfs", "install", "--skip-repo")
		}, true},
		"set up twice": {"--force", func(dir string, begin begin) {
			begin(true, dir)
			run(t, dir, "lfs", "install", "--local")
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "config"))
			if c.global != "" {
				run(t, t.TempDir(), "lfs", "install", "--skip-repo", c.global)
			}
			for _, backend := range []string{Git, Worktrunk} {
				dir, trust := guarded(t), &Trust{}
				run(t, dir, "-c", "filter.lfs.process=git-lfs filter-process", "add", largeFile(t, dir), ".gitattributes")
				run(t, dir, "commit", "-qm", "large file")
				c.set(dir, func(limited bool, dirs ...string) { trust.Begin(t.Context(), limited, dirs...) })
				w, err := (&Batch{Backend: backend, Trust: trust}).Create(t.Context(), dir, t.TempDir(), "r", "c")
				if !c.real && (err == nil || !strings.Contains(err.Error(), "a.bin needs the Git filter lfs") || !strings.Contains(err.Error(), "changed during the run")) || c.real && err != nil {
					t.Error(backend, err)
				}
				if err == nil && readFile(t, w.Root+"/a.bin") != "content\n" {
					t.Error(backend, readFile(t, w.Root+"/a.bin"))
				}
			}
		})
	}
}

// A file in one of the run's repositories belongs to that, also if the owner's
// own config is a link to it or includes it.
func TestGlobalConfigInARepository(t *testing.T) {
	for name, c := range map[string]struct {
		attached bool
		global   func(file, global string)
		moved    string // where the agent puts a link to somewhere else
	}{
		"link":           {false, func(file, global string) { link(t, file, filepath.Dir(global), filepath.Base(global)) }, ""},
		"link to a link": {false, func(file, global string) { link(t, file, filepath.Dir(global), filepath.Base(global)) }, "conf/gitconfig"},
		"include of a link": {false, func(file, global string) {
			link(t, file, filepath.Dir(global), "x.inc")
			write(t, filepath.Dir(global), filepath.Base(global), "[include]\n\tpath = x.inc\n")
		}, ""},
		"include": {false, func(file, global string) {
			write(t, filepath.Dir(global), filepath.Base(global), "[include]\n\tpath = "+file+"\n")
		}, ""},
		"include, and a link to its directory": {false, func(file, global string) {
			write(t, filepath.Dir(global), filepath.Base(global), "[include]\n\tpath = "+file+"\n")
		}, "conf"},
		"include from an attached repository": {true, func(file, global string) {
			write(t, filepath.Dir(global), filepath.Base(global), "[include]\n\tpath = "+file+"\n")
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir, lib, ran := guarded(t), guarded(t), filepath.Join(t.TempDir(), "ran")
			from := dir
			if c.attached {
				from = lib
			}
			write(t, dir, ".git/info/attributes", "* filter=x\n")
			write(t, from, "conf/gitconfig", "[filter \"x\"]\n\tsmudge = tr a-z A-Z\n")
			global := filepath.Join(t.TempDir(), "config")
			c.global(filepath.Join(from, "conf/gitconfig"), global)
			t.Setenv("GIT_CONFIG_GLOBAL", global)
			trust := &Trust{}
			ctx := trust.Begin(t.Context(), true, dir, lib)
			create := func(backend, name string) (*Checkout, error) {
				return (&Batch{Backend: backend, Trust: trust}).Create(t.Context(), dir, t.TempDir(), "r", name)
			}
			if w, err := create(Git, "before"); err != nil || readFile(t, w.Root+"/main.go") != "M\n" {
				t.Fatal("nobody changed it:", err)
			}
			rules := protectRules(dir)
			rules.Frozen = []Frozen{{Dir: lib, Whole: true}}
			s, err := Take(ctx, rules)
			if err != nil {
				t.Fatal(err)
			}
			to, filter := from, "x"
			if c.moved != "" {
				to, filter = t.TempDir(), "new"
				write(t, dir, ".git/info/attributes", "* filter=new\n")
				if err := os.RemoveAll(filepath.Join(from, c.moved)); err != nil {
					t.Fatal(err)
				}
				link(t, filepath.Join(to, c.moved), from, c.moved)
			}
			write(t, to, "conf/gitconfig", "[filter \""+filter+"\"]\n\tsmudge = touch '"+ran+"'; cat\n")
			if found, err := s.Changes(ctx); err != nil || !slices.ContainsFunc(found, func(c Change) bool {
				return c.Kind == ChangeControl && (strings.HasSuffix(c.Path, "gitconfig") || strings.HasSuffix(c.Path, "conf"))
			}) {
				t.Error(found, err)
			}
			for _, backend := range []string{Git, Worktrunk} {
				if _, err := create(backend, backend); err == nil || !strings.Contains(err.Error(), "needs the Git filter "+filter) {
					t.Error(backend, err)
				}
			}
			if _, err := os.Stat(ran); err == nil {
				t.Error("it ran")
			}
		})
	}
}

// largeFile returns the name of a new file that LFS has to look after.
func largeFile(t *testing.T, dir string) string {
	t.Helper()
	write(t, dir, ".gitattributes", "*.bin filter=lfs\n")
	write(t, dir, "a.bin", "content\n")
	return "a.bin"
}

// A filter of the owner's own config can still go by that of the repository.
func TestNewWorktreeStartsNothingOfAnAgentThroughLFS(t *testing.T) {
	if _, err := exec.LookPath("git-lfs"); err != nil {
		t.Skip("git-lfs not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "config"))
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	run(t, t.TempDir(), "lfs", "install", "--skip-repo")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("LFS-Authenticate", `Basic realm="x"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)
	set := func(dir string) {
		write(t, dir, ".gitattributes", "*.bin filter=lfs\n")
		write(t, dir, "a.bin", "content\n")
		run(t, dir, "add", ".")
		run(t, dir, "commit", "-qm", "large file")
		run(t, dir, "remote", "add", "origin", "ssh://git@127.0.0.1:1/x")
		run(t, dir, "config", "credential.helper", "!true")
	}
	for name, c := range map[string]struct {
		config map[string]string
		gone   bool // the file has to be downloaded
	}{
		"errors":    {map[string]string{"remote.origin.url": server.URL + "/x", "lfs.skipdownloaderrors": "true"}, true},
		"include":   {map[string]string{"remote.origin.url": server.URL + "/x", "includeIf.gitdir:**/worktrees/**.path": "x.inc"}, true},
		"ssh":       {map[string]string{"core.sshCommand": "PROGRAM"}, true},
		"transfer":  {map[string]string{"lfs.standalonetransferagent": "x", "lfs.customtransfer.x.path": "PROGRAM"}, true},
		"password":  {map[string]string{"remote.origin.url": server.URL + "/x", "credential.helper": "PROGRAM"}, true},
		"extension": {map[string]string{"lfs.extension.x.smudge": "PROGRAM", "lfs.extension.x.clean": "cat", "lfs.extension.x.priority": "0"}, false},
		"exclude":   {map[string]string{"lfs.fetchexclude": "*"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			withLimits(t, set, func(t *testing.T, dir string, create func(string) (*Checkout, error)) {
				ran := filepath.Join(t.TempDir(), "ran")
				touching(t, filepath.Dir(ran), "program", ran)
				write(t, dir, ".git/x.inc", "[credential]\n\thelper = "+filepath.Dir(ran)+"/program\n")
				for key, value := range c.config {
					run(t, dir, "config", key, strings.ReplaceAll(value, "PROGRAM", filepath.Dir(ran)+"/program"))
				}
				if c.gone {
					remove(t, dir, ".git/lfs/objects")
				}
				w, err := create(dir)
				if (err != nil) != (c.gone || name == "extension") {
					t.Error(err)
				}
				if err == nil && readFile(t, w.Root+"/a.bin") != "content\n" {
					t.Error("a pointer")
				}
				if _, err := os.Stat(ran); err == nil {
					t.Error("it ran")
				}
			})
		})
	}
}

// If LFS is set up too late, the worktree would have pointers in it.
func TestLFSThatIsSetUpTooLate(t *testing.T) {
	if _, err := exec.LookPath("git-lfs"); err != nil {
		t.Skip("git-lfs not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "config"))
	withLimits(t, func(dir string) {
		run(t, dir, "lfs", "install", "--local")
		write(t, dir, ".gitattributes", "*.bin filter=lfs\n")
		write(t, dir, "a.bin", "content\n")
		run(t, dir, "add", ".")
		run(t, dir, "commit", "-qm", "large file")
		run(t, dir, "lfs", "uninstall", "--local")
	}, func(t *testing.T, dir string, create func(string) (*Checkout, error)) {
		run(t, dir, "lfs", "install", "--local")
		if _, err := create(dir); err == nil || !strings.Contains(err.Error(), "a.bin needs the Git filter lfs, which is turned off") {
			t.Error(err)
		}
	})
}

// Newer versions of Git can take hooks from config, where core.hooksPath doesn't
// matter. The tests may run with an older one.
func TestHooksInConfigAreOff(t *testing.T) {
	t.Parallel()
	dir := guarded(t)
	run(t, dir, "config", "hook.x.command", "true")
	c, err := findCheckout(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	env, _, err := c.overrides(t.Context(), "smudge")
	if i := slices.IndexFunc(env, func(s string) bool { return strings.HasSuffix(s, "=hook.x.enabled") }); err != nil || i < 0 || !strings.HasSuffix(env[i+1], "=false") {
		t.Error(env, err)
	}
}

// Until an agent with limits starts, all is as Git does it.
func TestOwnersHooksRunWithoutLimits(t *testing.T) {
	for _, backend := range []string{Git, Worktrunk} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			if _, err := exec.LookPath("wt"); err != nil && backend == Worktrunk {
				t.Skip("Worktrunk not installed")
			}
			dir, ran := guarded(t), filepath.Join(t.TempDir(), "ran")
			touching(t, dir, ".git/hooks/post-checkout", ran)
			run(t, dir, "config", "filter.x.smudge", "tr a-z A-Z")
			write(t, dir, ".git/info/attributes", "* filter=x\n")
			batch := &Batch{Backend: backend, Trust: &Trust{}}
			for _, name := range []string{"a", "b"} {
				w, err := batch.Create(t.Context(), dir, t.TempDir(), "r", name)
				if err != nil {
					t.Fatal(err)
				}
				if got := readFile(t, w.Root+"/main.go"); got != "M\n" {
					t.Error(got)
				}
				if err := os.Remove(ran); err != nil {
					t.Error(err)
				}
				batch.Trust.Begin(t.Context(), false, dir)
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

// A patch needs no files outside the sparse checkout, so none may be fetched.
func TestAppliedPatchInASparsePartialClone(t *testing.T) {
	source := guarded(t)
	run(t, source, "config", "uploadpack.allowFilter", "true")
	dir := filepath.Join(t.TempDir(), "clone")
	run(t, source, "clone", "-q", "--filter=blob:none", "--sparse", "file://"+source, dir)
	missing := func() string {
		t.Helper()
		out, err := command(t.Context(), dir, Git, "rev-list", "--objects", "--all", "--missing=print")
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for line := range strings.Lines(out) {
			if strings.HasPrefix(line, "?") {
				lines = append(lines, line)
			}
		}
		slices.Sort(lines)
		return strings.Join(lines, "")
	}
	before := missing()
	if before == "" {
		t.Fatal("nothing is missing")
	}
	patch := []byte("diff --git a/new.txt b/new.txt\nnew file mode 100644\n--- /dev/null\n+++ b/new.txt\n@@ -0,0 +1 @@\n+patched\n")
	for i, limited := range []bool{false, true} {
		trust := &Trust{}
		trust.Begin(t.Context(), limited, dir)
		w, err := (&Batch{Backend: Git, Trust: trust}).Create(t.Context(), dir, t.TempDir(), "r", fmt.Sprint(i))
		if err != nil {
			t.Fatal(limited, err)
		}
		if err := w.Apply(t.Context(), patch); err != nil {
			t.Fatal(limited, err)
		}
		if got := readFile(t, filepath.Join(w.Root, "new.txt")); got != "patched\n" {
			t.Errorf("limited %t: %q", limited, got)
		}
		if after := missing(); after != before {
			t.Errorf("limited %t: fetched files; missing before:\n%safter:\n%s", limited, before, after)
		}
	}
}
