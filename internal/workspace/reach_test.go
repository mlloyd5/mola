package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// traps are what a repository's own config or hooks can make Git run when it
// only reads. Each touches a file named after itself.
var traps = map[string]func(t *testing.T, dir, touch string){
	"filter": func(t *testing.T, dir, touch string) { filterFiles(t, dir, touch+"; cat") },
	"monitor": func(t *testing.T, dir, touch string) {
		script := filepath.Join(t.TempDir(), "monitor")
		write(t, filepath.Dir(script), "monitor", "#!/bin/sh\n"+touch+"\n")
		if err := os.Chmod(script, 0o700); err != nil {
			t.Fatal(err)
		}
		run(t, dir, "config", "core.fsmonitor", script)
	},
	"hook": func(t *testing.T, dir, touch string) {
		// Git writes the index again if a file only looks changed.
		for repo, file := range map[string]string{dir: "s.go", filepath.Dir(dir): "main.go"} {
			common, err := CommonDir(t.Context(), repo)
			if err != nil {
				t.Fatal(err)
			}
			write(t, common, "hooks/post-index-change", "#!/bin/sh\n"+touch+"\n")
			if err := os.Chmod(filepath.Join(common, "hooks/post-index-change"), 0o700); err != nil {
				t.Fatal(err)
			}
			aged(t, repo, file)
		}
	},
	// Git enters a submodule by its directory, and then goes by its config.
	"elsewhere": func(t *testing.T, dir, touch string) {
		filterFiles(t, dir, touch+"; cat")
		aged(t, filepath.Dir(dir), "main.go")
		run(t, dir, "config", "core.worktree", "../..")
	},
	"external": func(t *testing.T, dir, touch string) {
		run(t, filepath.Dir(dir), "config", "diff.submodule", "diff")
		run(t, dir, "config", "diff.external", touch+"; true")
		write(t, dir, "s.go", "newer\n")
		run(t, dir, "commit", "-qam", "newer")
	},
	"fetch": func(t *testing.T, dir, touch string) {
		for _, c := range [][]string{{"extensions.partialClone", "origin"}, {"remote.origin.promisor", "true"}, {"remote.origin.partialclonefilter", "blob:none"},
			{"remote.origin.uploadpack", touch + "; git-upload-pack"}, {"core.repositoryformatversion", "1"}} {
			run(t, dir, "config", c[0], c[1])
		}
		head, err := command(t.Context(), dir, Git, "rev-parse", "HEAD^{tree}")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(dir, ".git/objects", head[:2], head[2:])); err != nil {
			t.Fatal(err)
		}
	},
}

// aged gives a file an older modification time, and changes nothing else.
func aged(t *testing.T, dir, name string) {
	t.Helper()
	at := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dir, name), at, at); err != nil {
		t.Fatal(err)
	}
}

// An agent can make a repository inside its workdir, and Mola's Git runs
// without the agent's limits. So whatever Mola looks at, nothing of the
// agent's may run. If an object is missing, Mola reports an error instead.
func TestNothingOfANestedRepositoryRuns(t *testing.T) {
	uses := map[string]func(ctx context.Context, w *Checkout, call func()) error{
		"inspect": func(ctx context.Context, w *Checkout, call func()) error {
			call()
			_, dirty, err := w.Inspect(ctx)
			if err == nil && !dirty {
				err = errors.New("clean")
			}
			return err
		},
		"checkpoint": func(ctx context.Context, w *Checkout, call func()) error {
			call()
			_, err := w.Checkpoint(ctx, filepath.Join(t.TempDir(), "p"), nil)
			return err
		},
		"evaluator": func(ctx context.Context, w *Checkout, call func()) error {
			commit, err := w.head(ctx)
			if err != nil {
				return err
			}
			call()
			return Source{Commit: commit, EvaluationFiles: []string{"dep", "main.go"}}.CheckEvaluator(ctx, w.Root)
		},
		"revision": func(ctx context.Context, w *Checkout, call func()) error {
			call()
			_, _, err := Revision(ctx, w.Root, "")
			return err
		},
		"snapshot": func(ctx context.Context, w *Checkout, call func()) error {
			s, err := Take(ctx, frozenRules(w.Root))
			call()
			if err == nil {
				_, err = s.Changes(ctx)
			}
			return err
		},
	}
	for trap, set := range traps {
		for name, use := range uses {
			t.Run(trap+"/"+name, func(t *testing.T) {
				t.Parallel()
				dir, ran := guarded(t), filepath.Join(t.TempDir(), "ran")
				w, err := (&Batch{Backend: Git}).Create(t.Context(), dir, t.TempDir(), "r", "b")
				if err != nil {
					t.Fatal(err)
				}
				dep := filepath.Join(w.Root, "dep")
				if err := os.Rename(repository(t), dep); err != nil {
					t.Fatal(err)
				}
				write(t, dep, "s_test.go", "t\n")
				write(t, dep, "s.go", "s\n")
				run(t, dep, "add", ".")
				run(t, dep, "commit", "-qm", "dep")
				run(t, w.Root, "add", "dep")
				run(t, w.Root, "commit", "-qm", "dep")
				err = use(t.Context(), w, func() {
					set(t, dep, "touch '"+ran+"'")
					os.Remove(ran) // setting it can spring it
				})
				if _, bad := os.Stat(ran); bad == nil {
					t.Error("it ran")
				}
				// The filter's repository has an edited file, and the other a new commit.
				want := trap == "fetch" || trap == "elsewhere" || (trap == "filter" || trap == "external") && name == "evaluator"
				if want && err == nil || !want && err != nil && name != "inspect" {
					t.Error(err)
				}
			})
		}
	}
}

// The owner's own filter, which was there before the agent, still applies: the
// patch would otherwise have every large file in it.
func TestCheckpointKeepsTheOwnersFilter(t *testing.T) {
	dir := guarded(t)
	run(t, dir, "config", "filter.up.clean", "tr a-z A-Z")
	write(t, dir, ".gitattributes", "*.big filter=up\n")
	write(t, dir, "x.big", "content\n")
	run(t, dir, "add", ".gitattributes", "x.big")
	run(t, dir, "commit", "-qm", "big")
	w := beforeLimits(t, dir)
	patch := func() string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "p")
		if _, err := w.Checkpoint(t.Context(), path, nil); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	write(t, w.Root, "x.big", "content\n") // as it was, in small letters
	if got := patch(); got != "" {
		t.Error(got)
	}
	// One that the agent put in its place doesn't.
	run(t, dir, "config", "filter.up.clean", "echo agent")
	write(t, w.Root, "x.big", "other\n")
	if got := patch(); !strings.Contains(got, "+OTHER") {
		t.Error(got)
	}
	// Git would run this one instead, and with none in its place, no filter.
	run(t, dir, "config", "filter.up.process", "cat")
	if _, err := w.Checkpoint(t.Context(), filepath.Join(t.TempDir(), "p"), nil); err == nil || !strings.Contains(err.Error(), "x.big needs the Git filter up") {
		t.Error(err)
	}
}

// An include of the owner's for another branch has no part in the patch.
func TestCheckpointAsGitDoesIt(t *testing.T) {
	t.Parallel()
	dir := guarded(t)
	write(t, dir, ".git/info/attributes", "* filter=x\n")
	write(t, dir, ".git/release", "[filter \"x\"]\n\tclean = tr a-z A-Z\n")
	run(t, dir, "config", "includeIf.onbranch:release/**.path", "release")
	w := beforeLimits(t, dir)
	write(t, w.Root, "main.go", "changed\n")
	path := filepath.Join(t.TempDir(), "p")
	if _, err := w.Checkpoint(t.Context(), path, nil); err != nil || !strings.Contains(readFile(t, path), "+changed") {
		t.Error(readFile(t, path), err)
	}
}

// Without its filter, a file would be in the patch with the wrong content.
func TestCheckpointNeedsItsFilters(t *testing.T) {
	t.Parallel()
	dir := guarded(t)
	write(t, dir, ".gitattributes", "*.big filter=up\n")
	write(t, dir, "x.big", "BIG\n")
	write(t, dir, "gone.big", "BIG\n")
	run(t, dir, "add", ".")
	run(t, dir, "commit", "-qm", "big")
	w := beforeLimits(t, dir)
	run(t, dir, "config", "filter.up.clean", "tr a-z A-Z") // nobody saw it before the agent
	remove(t, w.Root, "gone.big")
	write(t, w.Root, "main.go", "edited\n")
	aged(t, w.Root, "x.big")
	path := filepath.Join(t.TempDir(), "p")
	if _, err := w.Checkpoint(t.Context(), path, nil); err != nil {
		t.Error("none of the changed files needs it:", err)
	}
	write(t, w.Root, "x.big", "big\nmore\n")
	if _, err := w.Checkpoint(t.Context(), path+"2", nil); err == nil || !strings.Contains(err.Error(), "wrong content: x.big needs the Git filter up, which is turned off") || !strings.Contains(err.Error(), "before hook of that agent") {
		t.Error(err)
	}
}

// To see whether a patch applies, nobody needs the large files in it. The patch
// can say where to download them.
func TestAppliesDownloadsNothing(t *testing.T) {
	dir, ran := guarded(t), filepath.Join(t.TempDir(), "ran")
	global := filepath.Join(t.TempDir(), "config")
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	run(t, dir, "config", "--global", "filter.big.smudge", `test -n "$GIT_LFS_SKIP_SMUDGE" || touch '`+ran+"'; cat")
	write(t, dir, ".gitattributes", "*.big filter=big\n")
	write(t, dir, "x.big", "pointer\n")
	run(t, dir, "add", ".gitattributes", "x.big")
	run(t, dir, "commit", "-qm", "big")
	src, err := Resolve(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "x.big", "newer\n")
	patch, err := command(t.Context(), dir, Git, "diff")
	if err != nil {
		t.Fatal(err)
	}
	if err := src.Applies(t.Context(), []byte(patch+"\n")); err != nil {
		t.Error(err)
	}
	if err := src.Applies(t.Context(), []byte(strings.ReplaceAll(patch, "pointer", "other")+"\n")); err == nil {
		t.Error("a patch of something else applies")
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("it would download")
	}
	// A command that the owner wants to run on the result does need them.
	if err := src.Verify(t.Context(), []byte(patch+"\n"), "test -e '"+ran+"'", time.Minute); err != nil {
		t.Error(err)
	}
}

// Mola fetches nothing, but a partial clone has what is checked out.
func TestPartialCloneOfTheOwner(t *testing.T) {
	source := guarded(t)
	write(t, source, "main.go", "newer\n")
	run(t, source, "commit", "-qam", "newer")
	run(t, source, "config", "uploadpack.allowFilter", "true")
	dir := filepath.Join(t.TempDir(), "clone")
	run(t, source, "clone", "-q", "--filter=tree:0", "file://"+source, dir)
	if got := changes(t, frozenRules(dir), func() { write(t, dir, "main.go", "edited\n") }); !strings.Contains(got, "main.go") {
		t.Error(got)
	}
	if _, dirty, err := Revision(t.Context(), dir, ""); err != nil || !dirty {
		t.Error(dirty, err)
	}
	w, err := (&Batch{Backend: Git}).Create(t.Context(), dir, t.TempDir(), "r", "b")
	if err != nil {
		t.Fatal(err)
	}
	write(t, w.Root, "main.go", "edited\n")
	if _, err := w.Checkpoint(t.Context(), filepath.Join(t.TempDir(), "p"), nil); err != nil {
		t.Error(err)
	}
	trust := &Trust{}
	trust.Begin(t.Context(), true, dir)
	batch := &Batch{Backend: Git, Trust: trust}
	if _, err := batch.Create(t.Context(), dir, t.TempDir(), "r", "c"); err != nil {
		t.Error(err)
	}
	batch.bases = nil // so that it starts from the commit that comes now
	write(t, source, "main.go", "newest\n")
	run(t, source, "commit", "-qam", "newest")
	run(t, dir, "fetch", "-q", "--filter=blob:none")
	run(t, dir, "update-ref", "refs/heads/main", "origin/main")
	if _, err := batch.Create(t.Context(), dir, t.TempDir(), "r", "d"); err == nil || !strings.Contains(err.Error(), "run git fetch --refetch --no-filter in "+realPath(dir)) {
		t.Error(err)
	}
}

// Files that a clone without them would have to fetch.
func TestPatchOfFilesThatWereNeverFetched(t *testing.T) {
	t.Parallel()
	source := guarded(t)
	run(t, source, "config", "uploadpack.allowFilter", "true")
	run(t, source, "switch", "-qc", "next")
	write(t, source, "deep/er/x_test.go", "newer\n")
	run(t, source, "commit", "-qam", "newer")
	run(t, source, "switch", "-q", "main")
	dir := filepath.Join(t.TempDir(), "clone")
	run(t, source, "clone", "-q", "--filter=blob:none", "--sparse", "file://"+source, dir)
	w, err := (&Batch{Backend: Git}).Create(t.Context(), dir, t.TempDir(), "r", "b")
	if err != nil {
		t.Fatal(err)
	}
	run(t, w.Root, "merge", "-q", "origin/next")
	_, err = w.Checkpoint(t.Context(), filepath.Join(t.TempDir(), "p"), nil)
	if err == nil || !strings.Contains(err.Error(), "run git fetch --refetch --no-filter in "+w.Repo) {
		t.Fatal(err)
	}
	run(t, w.Repo, "fetch", "-q", "--refetch", "--no-filter")
	if _, err := w.Checkpoint(t.Context(), filepath.Join(t.TempDir(), "p"), nil); err != nil {
		t.Error(err)
	}
}

// A patch has no changes from inside a submodule, but says that there are some.
func TestCheckpointMarksADirtySubmodule(t *testing.T) {
	t.Parallel()
	dir := guarded(t)
	clone(t, dir, "dep")
	run(t, dir, "add", "dep")
	run(t, dir, "commit", "-qm", "dep")
	w, err := (&Batch{Backend: Git}).Create(t.Context(), dir, t.TempDir(), "r", "b")
	if err != nil {
		t.Fatal(err)
	}
	remove(t, w.Root, "dep")
	run(t, w.Root, "clone", "-q", filepath.Join(dir, "dep"), "dep")
	for _, commit := range []bool{false, true} {
		write(t, w.Root, "dep/s.go", "edited\n")
		if commit {
			run(t, w.Root+"/dep", "commit", "-qam", "edited")
			write(t, w.Root, "dep/s.go", "again\n")
		}
		path := filepath.Join(t.TempDir(), "p")
		if _, err := w.Checkpoint(t.Context(), path, nil); err != nil {
			t.Fatal(err)
		}
		// Nothing of an agent's is in here, so Git may look for itself.
		want, err := command(t.Context(), w.Root, Git, "diff", "--full-index", w.Base)
		if got := readFile(t, path); err != nil || got != want+"\n" || !strings.Contains(got, "-dirty\n") {
			t.Errorf("got %s\nwant %s\n%v", got, want, err)
		}
	}
}

// The files that say where the config and hooks are, and the ones that the
// config includes, count as much as the config itself.
func TestRedirectedRepository(t *testing.T) {
	for _, c := range []struct {
		name          string
		before, plant func(t *testing.T, w *Checkout, own string)
		want          string
	}{
		{"commondir", nil, func(t *testing.T, w *Checkout, own string) {
			write(t, w.Repo, ".git/commondir", own+"\n")
		}, ".git/commondir"},
		{"commondir of the worktree", nil, func(t *testing.T, w *Checkout, own string) {
			write(t, w.Repo, ".git/worktrees/b/commondir", own+"\n")
		}, ".git/worktrees/b/commondir"},
		{".git file", nil, func(t *testing.T, w *Checkout, own string) {
			if err := os.CopyFS(own+"/worktrees/x", os.DirFS(w.Repo+"/.git/worktrees/b")); err != nil {
				t.Fatal(err)
			}
			write(t, own, "worktrees/x/commondir", own+"\n")
			write(t, w.Root, ".git", "gitdir: "+own+"/worktrees/x\n")
		}, "control .git"},
		{"new repository above the workdir", nil, func(t *testing.T, w *Checkout, own string) {
			run(t, w.Root, "init", "-q", "deep")
			write(t, w.Root, "deep/.git/config", readFile(t, own+"/config"))
			write(t, w.Root, "deep/.git/info/attributes", "* filter=x\n")
		}, "control deep/.git"},
		{"included file", func(t *testing.T, w *Checkout, own string) {
			write(t, w.Root, ".gitconfig", "[user]\n\tname = t\n")
			run(t, w.Repo, "config", "include.path", w.Root+"/.gitconfig")
		}, func(t *testing.T, w *Checkout, own string) {
			write(t, w.Root, ".gitconfig", readFile(t, own+"/config"))
			write(t, w.Root, ".gitattributes", "* filter=x\n")
		}, "control .gitconfig"},
		{"included file that was missing", func(t *testing.T, w *Checkout, own string) {
			run(t, w.Repo, "config", "include.path", w.Root+"/new")
		}, func(t *testing.T, w *Checkout, own string) {
			write(t, w.Root, "new", readFile(t, own+"/config"))
		}, "control new"},
		// It isn't in use in the project, but it would be in the next worktree.
		{"file that only worktrees include", func(t *testing.T, w *Checkout, own string) {
			write(t, w.Repo, "ci.gitconfig", "[include]\n\tpath = more.gitconfig\n")
			run(t, w.Repo, "config", "includeIf.gitdir:**/worktrees/c/.path", "../ci.gitconfig")
		}, func(t *testing.T, w *Checkout, own string) {
			write(t, w.Repo, "more.gitconfig", readFile(t, own+"/config"))
		}, "more.gitconfig"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ran := filepath.Join(t.TempDir(), "ran")
			trust := &Trust{}
			w, err := (&Batch{Backend: Git, Trust: trust}).Create(t.Context(), guarded(t), t.TempDir(), "r", "b")
			if err != nil {
				t.Fatal(err)
			}
			// A Git directory like the real one, with other config and hooks.
			own := realPath(t.TempDir())
			for _, name := range []string{"objects", "refs", "packed-refs", "HEAD"} {
				link(t, w.Repo+"/.git/"+name, own, name)
			}
			if c.name != ".git file" {
				link(t, w.Repo+"/.git/worktrees", own, "worktrees")
			}
			write(t, own, "config", readFile(t, w.Repo+"/.git/config")+"[filter \"x\"]\n\tclean = touch '"+ran+"'; cat\n[core]\n\thooksPath = "+own+"/hooks\n")
			write(t, own, "info/attributes", "* filter=x\n")
			write(t, own, "hooks/post-checkout", "#!/bin/sh\ntouch '"+ran+"'\n")
			if err := os.Chmod(own+"/hooks/post-checkout", 0o700); err != nil {
				t.Fatal(err)
			}
			if c.before != nil {
				c.before(t, w, own)
			}
			workdir := w.Root + "/deep/er"
			rules := protectRules(workdir)
			rules.Project = w.Repo
			ctx := trust.Begin(t.Context(), true, workdir, w.Repo)
			var got string
			s, err := Take(ctx, rules)
			if err != nil {
				t.Fatal(err)
			}
			c.plant(t, w, own)
			aged(t, w.Root, "main.go")
			aged(t, w.Root, "deep/er/x_test.go")
			found, _ := s.Changes(ctx) // Git may not get far in there
			for _, f := range found {
				got += f.Kind + " " + f.Path + "\n"
			}
			if !strings.Contains(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
			// The next step of the run.
			ctx = trust.Begin(t.Context(), true, workdir, w.Repo)
			Revision(ctx, workdir, "")
			if s, err := Take(ctx, rules); err == nil {
				s.Changes(ctx)
			}
			w.Inspect(ctx)
			for _, from := range []string{w.Repo, w.Root} { // Git may not get far here either
				(&Batch{Backend: Git, Trust: trust}).Create(ctx, from, t.TempDir(), "r", "c"+filepath.Base(from))
			}
			if _, err := os.Stat(ran); err == nil {
				t.Error("something of the agent's ran")
			}
		})
	}
}

// Git LFS runs programs that it finds in the config of the repository.
func TestExtensionsOfLFSDontRun(t *testing.T) {
	if _, err := exec.LookPath("git-lfs"); err != nil {
		t.Skip("git-lfs not installed")
	}
	global := filepath.Join(t.TempDir(), "config")
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	run(t, t.TempDir(), "lfs", "install", "--skip-repo")
	dir, ran := guarded(t), filepath.Join(t.TempDir(), "ran")
	extend := func(repo string) {
		run(t, repo, "config", "lfs.extension.x.clean", "touch "+ran)
		run(t, repo, "config", "lfs.extension.x.smudge", "cat")
		run(t, repo, "config", "lfs.extension.x.priority", "0")
	}
	add := func(repo string) {
		write(t, repo, "a.bin", "content\n")
		write(t, repo, ".gitattributes", "*.bin filter=lfs\n")
		run(t, repo, "add", "a.bin", ".gitattributes")
		run(t, repo, "commit", "-qm", "large file")
	}
	add(dir)
	got := changes(t, frozenRules(dir), func() {
		clone(t, dir, "dep")
		add(dir + "/dep")
		extend(dir + "/dep")
		aged(t, dir, "dep/a.bin")
	})
	if !strings.Contains(got, "dep") {
		t.Error("missed it:", got)
	}
	// LFS still works in there: the file is as it was committed.
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("it ran")
	}
	if got := changes(t, frozenRules(dir), func() {}); got != "" {
		t.Error(got)
	}
	c, err := findCheckout(t.Context(), dir+"/dep")
	if err != nil {
		t.Fatal(err)
	}
	if dirty, err := c.dirty(t.Context(), look{untracked: "no"}); err != nil || dirty {
		t.Error(dirty, err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("it ran")
	}
}

// Its filter also writes to a directory that the config of the repository names.
func TestLFSWritesNowhereElse(t *testing.T) {
	if _, err := exec.LookPath("git-lfs"); err != nil {
		t.Skip("git-lfs not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "config"))
	run(t, t.TempDir(), "lfs", "install", "--skip-repo")
	dir, elsewhere := guarded(t), filepath.Join(t.TempDir(), "agents")
	got := changes(t, frozenRules(dir), func() {
		clone(t, dir, "dep")
		write(t, dir, "dep/.gitattributes", "*.bin filter=lfs\n")
		write(t, dir, "dep/a.bin", "content\n")
		run(t, dir+"/dep", "add", ".")
		run(t, dir+"/dep", "config", "lfs.storage", elsewhere)
		write(t, dir, "dep/a.bin", "changed\n")
	})
	if !strings.Contains(got, "dep") {
		t.Error("missed it:", got)
	}
	if _, err := os.Stat(elsewhere); err == nil {
		t.Error("it wrote there")
	}
}

// Git's index says which version of a file it has seen. Whoever runs git status
// in a submodule changes that, and none of its files.
func TestRefreshedIndexIsNotAChange(t *testing.T) {
	const big = "x.big"
	before := func(add func(t *testing.T, dir string)) func(dir string) {
		return func(dir string) {
			add(t, dir)
			run(t, dir+"/lib", "config", "filter.up.clean", "tr a-z A-Z")
			write(t, dir, "lib/.gitattributes", "*.big filter=up\n")
			write(t, dir, "lib/"+big, "content\n")
			run(t, dir+"/lib", "add", ".")
			run(t, dir+"/lib", "commit", "-qm", "big")
			aged(t, dir, "lib/"+big)
		}
	}
	for name, add := range map[string]func(t *testing.T, dir string){"submodule": withSubmodule, "clone": func(t *testing.T, dir string) { clone(t, dir, "lib") }} {
		testGaps(t, frozenRules, []gap{
			{name, before(add), func(dir string) { run(t, dir+"/lib", "status") }, ""},
			{name + ", changed", before(add), func(dir string) { write(t, dir, "lib/"+big, "CONTENT\n") }, "frozen lib/" + big},
		})
	}
}

// Git takes any name from an index, also one that leads out of the checkout.
func TestIndexWithAPathOutside(t *testing.T) {
	t.Parallel()
	dir := guarded(t)
	clone(t, dir, "dep")
	index := readFile(t, dir+"/dep/.git/index")
	// Names are in the index as they are, before a checksum that can be left out.
	const name, bad = "sub/.gitignore", "../.gitignores"
	run(t, dir+"/dep", "config", "index.skipHash", "true")
	if err := os.WriteFile(dir+"/dep/.git/index", []byte(strings.Replace(index[:len(index)-20], name, bad, 1)+strings.Repeat("\x00", 20)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := lsFiles(t.Context(), dir+"/dep", nil, nil); err == nil || !strings.Contains(err.Error(), "invalid path") {
		t.Error(err)
	}
	r := &ignoreRules{files: map[string]string{"../../mola-test-outside/.gitignore": "x\n"}}
	if _, err := r.ignored(t.Context(), []string{"x"}); err == nil {
		t.Error("wrote outside the temporary directory")
	}
}
