package workspace

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// frozenRules forbid any change in dir, protectRules only some files.
func frozenRules(dir string) Rules {
	return Rules{Project: dir, Workdir: dir, State: filepath.Join(dir, ".mola"), Frozen: []Frozen{{Dir: dir, Whole: true, Refs: true}}}
}

func protectRules(dir string, patterns ...string) Rules {
	return Rules{Project: dir, Workdir: dir, State: filepath.Join(dir, ".mola"), Write: []string{dir}, Control: []string{"mola.yaml", "flows"}, Protect: patterns}
}

func link(t *testing.T, target, dir, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
}

func chmod(t *testing.T, dir, name string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(filepath.Join(dir, name), mode); err != nil {
		t.Fatal(err)
	}
}

type gap struct {
	name          string
	before, after func(dir string) // before the call, and during it
	want          string
}

// unlock lets the test's directory be removed.
func unlock(dir string) {
	filepath.WalkDir(dir, func(path string, d os.DirEntry, _ error) error {
		if d != nil && d.IsDir() {
			return os.Chmod(path, 0o700)
		}
		return nil
	})
}

func testGaps(t *testing.T, rules func(dir string) Rules, cases []gap) {
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := guarded(t)
			t.Cleanup(func() { unlock(dir) })
			if c.before != nil {
				c.before(dir)
			}
			if got := changes(t, rules(dir), func() { c.after(dir) }); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestFrozenCheckoutHidesNothing(t *testing.T) {
	newPackage := func(dir string) { write(t, dir, "pkg/a.go", "a\n"); write(t, dir, "pkg/b.go", "b\n") }
	// The second directory brought its own rule before the call.
	ignoring := func(dir string) {
		write(t, dir, ".gitignore", "build/\n.env\nsettings.local.json\n")
		run(t, dir, "commit", "-qam", "ignore")
		write(t, dir, "build/old.o", "x")
		write(t, dir, "cache/.gitignore", "*\n")
	}
	testGaps(t, frozenRules, []gap{
		{"changed in an untracked directory", newPackage, func(dir string) { write(t, dir, "pkg/a.go", "x\n") }, "frozen pkg/a.go"},
		{"deleted there", newPackage, func(dir string) { os.Remove(filepath.Join(dir, "pkg/a.go")) }, "frozen pkg/a.go"},
		{"added there", newPackage, func(dir string) { write(t, dir, "pkg/c.go", "c\n") }, "frozen pkg/c.go"},
		{"assume-unchanged", nil, func(dir string) {
			run(t, dir, "update-index", "--assume-unchanged", "main.go")
			write(t, dir, "main.go", "evil\n")
		}, "frozen main.go"},
		{"skip-worktree", nil, func(dir string) {
			run(t, dir, "update-index", "--skip-worktree", "main.go")
			write(t, dir, "main.go", "evil\n")
		}, "frozen main.go"},
		{"hidden by the owner", func(dir string) { run(t, dir, "update-index", "--assume-unchanged", "main.go") },
			func(dir string) { write(t, dir, "main.go", "evil\n") }, "frozen main.go"},
		{"hidden by the owner, not changed", func(dir string) { run(t, dir, "update-index", "--skip-worktree", "main.go") }, func(string) {}, ""},
		{"info/exclude", nil, func(dir string) {
			write(t, dir, ".git/info/exclude", "evil.go\n")
			write(t, dir, "evil.go", "x")
		}, "control .git/info/exclude, frozen evil.go"},
		{"new directory that ignores itself", nil, func(dir string) {
			write(t, dir, "evil/.gitignore", "*\n")
			write(t, dir, "evil/deep/evil.go", "x")
			write(t, dir, "evil/.env", "ignored before\n")
		}, "frozen evil/.gitignore, frozen evil/deep/evil.go"},
		{"old file hidden by a new rule", nil, func(dir string) {
			write(t, dir, ".gitignore", ".mola/\n.env\nsettings.local.json\ndirty.go\n")
		}, "frozen .gitignore"},
		{"ignored before, not any more", ignoring, func(dir string) {
			os.Remove(filepath.Join(dir, ".gitignore"))
			write(t, dir, "build/new.o", "x")
		}, "frozen .gitignore"},
		{"ignored before, with new rules inside", ignoring, func(dir string) {
			write(t, dir, "build/.gitignore", "!*\n")
			write(t, dir, "build/new.o", "x")
			write(t, dir, "cache/new", "x")
			clone(t, dir, "build/dep")
		}, ""},
		{"staged differently, file unchanged", func(dir string) {
			write(t, dir, "main.go", "1\n")
			run(t, dir, "add", "main.go")
			write(t, dir, "main.go", "2\n")
		},
			func(dir string) {
				write(t, dir, "main.go", "3\n")
				run(t, dir, "add", "main.go")
				write(t, dir, "main.go", "2\n")
			}, "frozen main.go"},
		// Another worktree's stash is in the same repository.
		{"stash entry", nil, func(dir string) { run(t, dir, "update-ref", "refs/stash", "HEAD") }, ""},
	})
}

// A reader in a worktree isn't blamed for branches that others make.
func TestWorktreeOfMolaDoesNotWatchSharedRefs(t *testing.T) {
	dir := guarded(t)
	tree := filepath.Join(dir, ".mola", "w")
	run(t, dir, "worktree", "add", "-q", "-b", "mola/r/a", tree)
	r := frozenRules(dir)
	r.Workdir, r.Frozen[0].Dir = tree, tree
	if got := changes(t, r, func() { run(t, dir, "tag", "v1"); run(t, dir, "branch", "other") }); got != "" {
		t.Fatal(got)
	}
	if got := changes(t, r, func() { run(t, tree, "commit", "-qm", "x", "--allow-empty") }); got != "frozen HEAD" {
		t.Fatal(got)
	}
}

// The same holds for an attached repo of which each branch has a worktree.
func TestAttachedWorktreeDoesNotWatchSharedRefs(t *testing.T) {
	dir, lib := guarded(t), guarded(t)
	tree := filepath.Join(dir, ".mola", "w")
	run(t, lib, "worktree", "add", "-q", "-b", "mola/r/a", tree)
	r := frozenRules(dir)
	r.Frozen = append(r.Frozen, Frozen{Dir: tree, Refs: true})
	if got := changes(t, r, func() { run(t, lib, "branch", "other") }); got != "" {
		t.Fatal(got)
	}
	r.Frozen[1].Dir = lib
	if got := changes(t, r, func() { run(t, lib, "branch", "third") }); got != "frozen refs/heads/third of "+realPath(lib) {
		t.Fatal(got)
	}
}

func TestProtectedFilesHideNowhere(t *testing.T) {
	testGaps(t, func(dir string) Rules { return protectRules(dir, "**/*_test.go", ".env") }, []gap{
		{"install", func(dir string) { write(t, dir, ".gitignore", "node_modules/\n") },
			func(dir string) { write(t, dir, "node_modules/d/dep_test.go", "x") }, ""},
		{"install next to a new rule", func(dir string) { write(t, dir, ".gitignore", "node_modules/\n") }, func(dir string) {
			write(t, dir, ".gitignore", "node_modules/\ndist/\n")
			write(t, dir, "node_modules/d/dep_test.go", "x")
		}, ""},
		{"install into a directory that ignores itself", func(dir string) { write(t, dir, ".venv/.gitignore", "*\n") },
			func(dir string) { write(t, dir, ".venv/lib/x_test.go", "x") }, ""},
		{"ignored file that was there", func(dir string) {
			write(t, dir, ".gitignore", "node_modules/\n")
			write(t, dir, "node_modules/d/dep_test.go", "x")
		},
			func(dir string) { write(t, dir, "node_modules/d/dep_test.go", "y") }, "protected node_modules/d/dep_test.go"},
		{"ignored by a new rule", nil, func(dir string) {
			write(t, dir, ".gitignore", "new_test.go\n")
			write(t, dir, ".git/info/exclude", "other_test.go\n")
			write(t, dir, "new_test.go", "x")
			write(t, dir, "other_test.go", "x")
			write(t, dir, "sub/.gitignore", "*\n")
			write(t, dir, "sub/x_test.go", "x")
		}, "protected new_test.go, protected other_test.go, protected sub/x_test.go, control .git/info/exclude"},
		{"ignored but committed", func(dir string) { write(t, dir, ".gitignore", "gen/\n") }, func(dir string) {
			write(t, dir, "gen/x_test.go", "x")
			run(t, dir, "add", "-f", "gen/x_test.go")
			run(t, dir, "commit", "-qm", "x")
		}, "protected gen/x_test.go"},
		{"commit hidden by git replace", nil, func(dir string) {
			write(t, dir, "main_test.go", "no\n")
			run(t, dir, "commit", "-qam", "x")
			write(t, dir, "main_test.go", "t\n")
			run(t, dir, "replace", "-f", "HEAD", "HEAD~1")
		}, "protected main_test.go"},
		{"only staged", nil, func(dir string) {
			write(t, dir, "main_test.go", "no\n")
			write(t, dir, "mola.yaml", "no\n")
			run(t, dir, "add", "main_test.go", "mola.yaml")
			write(t, dir, "main_test.go", "t\n")
			write(t, dir, "mola.yaml", "a: 1\n")
		}, "protected main_test.go, control mola.yaml"},
		{"staged as it was", func(dir string) { write(t, dir, "main_test.go", "earlier\n"); write(t, dir, "b_test.go", "earlier\n") },
			func(dir string) { run(t, dir, "add", ".") }, ""},
		{"unstaged", func(dir string) { write(t, dir, "main_test.go", "earlier\n"); run(t, dir, "add", ".") },
			func(dir string) { run(t, dir, "reset", "-q") }, ""},
		{"committed what an earlier step staged", func(dir string) {
			write(t, dir, "main_test.go", "earlier\n")
			run(t, dir, "add", "main_test.go")
			write(t, dir, "main_test.go", "t\n")
		}, func(dir string) { run(t, dir, "commit", "-qm", "x") }, ""},
		{"committed an earlier deletion", func(dir string) { os.Remove(filepath.Join(dir, "main_test.go")) },
			func(dir string) { run(t, dir, "commit", "-qam", "x") }, ""},
		{"committed with converted line ends", func(dir string) {
			run(t, dir, "config", "core.autocrlf", "true")
			write(t, dir, "main_test.go", "earlier\r\n")
			write(t, dir, "\"q\n_test.go", "earlier\r\n")
		}, func(dir string) { run(t, dir, "add", "."); run(t, dir, "commit", "-qm", "x") }, ""},
		{"in a new repository", nil, func(dir string) {
			run(t, dir, "init", "-q", "pkg")
			write(t, dir, "pkg/new_test.go", "x")
		}, "protected pkg/new_test.go"},
		{"linked file", func(dir string) { write(t, dir, "real/data.txt", "1"); link(t, "real/data.txt", dir, "link_test.go") },
			func(dir string) { write(t, dir, "real/data.txt", "2") }, "protected real/data.txt"},
		{"linked file, committed and restored", func(dir string) {
			write(t, dir, "real/data.txt", "1")
			link(t, "real/data.txt", dir, "link_test.go")
			run(t, dir, "add", ".")
			run(t, dir, "commit", "-qm", "link")
		}, func(dir string) {
			write(t, dir, "real/data.txt", "2")
			run(t, dir, "commit", "-qam", "x")
			write(t, dir, "real/data.txt", "1")
		}, "protected real/data.txt"},
		{"linked hook", func(dir string) {
			write(t, dir, "scripts/pre.sh", "1")
			link(t, "../../scripts/pre.sh", dir, ".git/hooks/pre-commit")
		},
			func(dir string) { write(t, dir, "scripts/pre.sh", "2") }, "control scripts/pre.sh"},
		{"linked hook that was missing", func(dir string) { link(t, "../../scripts/pre.sh", dir, ".git/hooks/pre-commit") },
			func(dir string) { write(t, dir, "scripts/pre.sh", "2") }, "control scripts/pre.sh"},
		{"linked skills", func(dir string) { write(t, dir, "skills/a/SKILL.md", "1"); link(t, "../skills", dir, ".claude/skills") },
			func(dir string) { write(t, dir, "skills/a/SKILL.md", "2") }, "control skills/a/SKILL.md"},
		{"linked flow", func(dir string) {
			write(t, dir, "shared/g.yaml", "1")
			link(t, "../shared/g.yaml", dir, "flows/g.yaml")
		},
			func(dir string) { write(t, dir, "shared/g.yaml", "2") }, "control shared/g.yaml"},
		{"links in a circle, and to everything", func(dir string) {
			link(t, "b", dir, ".claude/a")
			link(t, "a", dir, ".claude/b")
			link(t, "../..", dir, ".claude/up/top")
			write(t, dir, "x/l.md", "1")
			link(t, "../x", dir, "x/self")
			link(t, "../x", dir, ".claude/x")
		}, func(dir string) { write(t, dir, "main.go", "allowed\n") }, ""},
	})
}

// A link says something about itself, not about the file it leads to.
func TestLinksMadeOrRemovedByTheCall(t *testing.T) {
	testGaps(t, func(dir string) Rules { return protectRules(dir, "**/*_test.go", ".env") }, []gap{
		{"ignored link", func(dir string) { os.Remove(filepath.Join(dir, ".env")); write(t, dir, "real/env", "K=1\n") },
			func(dir string) { link(t, "real/env", dir, ".env") }, ""},
		{"ignored links in a row", func(dir string) {
			os.Remove(filepath.Join(dir, ".env"))
			write(t, dir, "real/env", "K=1\n")
			link(t, "env", dir, "real/link")
		}, func(dir string) { link(t, "real/link", dir, ".env") }, ""},
		{"new link", nil, func(dir string) { link(t, "main.go", dir, "new_test.go") }, "protected new_test.go"},
		{"new link to a new protected file", func(dir string) { os.Remove(filepath.Join(dir, ".env")) }, func(dir string) {
			write(t, dir, "new_test.go", "x")
			link(t, "new_test.go", dir, ".env")
		}, "protected new_test.go"},
		{"new link to a protected file that changed", func(dir string) { os.Remove(filepath.Join(dir, ".env")) }, func(dir string) {
			link(t, "main_test.go", dir, ".env")
			write(t, dir, "main_test.go", "no\n")
		}, "protected main_test.go"},
		{"second link to a file that changed", func(dir string) {
			os.Remove(filepath.Join(dir, ".env"))
			write(t, dir, "real/env", "1")
			link(t, "real/env", dir, "z_test.go")
		}, func(dir string) { link(t, "real/env", dir, ".env"); write(t, dir, "real/env", "2") }, "protected real/env"},
		{"removed link", func(dir string) { link(t, "main.go", dir, "l_test.go") },
			func(dir string) { os.Remove(filepath.Join(dir, "l_test.go")) }, "protected l_test.go"},
		{"removed link to a file that changed", func(dir string) { link(t, "main.go", dir, "l_test.go") },
			func(dir string) { os.Remove(filepath.Join(dir, "l_test.go")); write(t, dir, "main.go", "x") }, "protected l_test.go, protected main.go"},
		{"link to somewhere else", func(dir string) { link(t, "main.go", dir, "l_test.go") }, func(dir string) {
			os.Remove(filepath.Join(dir, "l_test.go"))
			link(t, "dirty.go", dir, "l_test.go")
		}, "protected l_test.go"},
		{"new link in control files", func(dir string) { write(t, dir, "skills/a.md", "1") },
			func(dir string) { link(t, "../skills", dir, ".claude/skills") }, "control .claude/skills"},
	})
}

func TestTrackedHooksDirectory(t *testing.T) {
	before := func(dir string) {
		write(t, dir, ".githooks/pre-commit", "1")
		run(t, dir, "add", ".")
		run(t, dir, "commit", "-qm", "hooks")
		run(t, dir, "config", "core.hooksPath", ".githooks")
	}
	testGaps(t, func(dir string) Rules { return protectRules(dir) }, []gap{
		{"changed", before, func(dir string) { write(t, dir, ".githooks/pre-commit", "2") }, "control .githooks/pre-commit"},
		{"committed and restored", before, func(dir string) {
			write(t, dir, ".githooks/pre-commit", "2")
			run(t, dir, "commit", "-qam", "x")
			write(t, dir, ".githooks/pre-commit", "1")
		}, "control .githooks/pre-commit"},
		{"staged and restored", before, func(dir string) {
			write(t, dir, ".githooks/pre-commit", "2")
			run(t, dir, "add", ".githooks")
			write(t, dir, ".githooks/pre-commit", "1")
		}, "control .githooks/pre-commit"},
		{"committed as it was", func(dir string) { before(dir); write(t, dir, ".githooks/pre-commit", "earlier") },
			func(dir string) { run(t, dir, "commit", "-qam", "x") }, ""},
	})
}

// What Git stores of a file's mode ships as well, also without a change on disk.
func TestModeInTheIndexOrACommit(t *testing.T) {
	const name = ".githooks/check.sh"
	before := func(mode os.FileMode) func(dir string) {
		return func(dir string) {
			write(t, dir, name, "1")
			chmod(t, dir, name, mode)
			run(t, dir, "add", ".")
			run(t, dir, "commit", "-qm", "hooks")
			run(t, dir, "config", "core.hooksPath", ".githooks")
		}
	}
	commit := func(dir string) { run(t, dir, "add", "-A"); run(t, dir, "commit", "-qm", "x") }
	for kind, rules := range map[string]func(string) Rules{
		"control":   func(dir string) Rules { return protectRules(dir) },
		"protected": func(dir string) Rules { r := protectRules(dir, ".githooks/**"); r.Control = nil; return r },
		"frozen": func(dir string) Rules { // where the agent may commit
			r := protectRules(dir)
			r.Control, r.Frozen = nil, []Frozen{{Dir: filepath.Join(dir, ".githooks")}}
			return r
		},
	} {
		testGaps(t, rules, []gap{
			{kind + ", committed and restored", before(0o755), func(dir string) {
				chmod(t, dir, name, 0o644)
				commit(dir)
				chmod(t, dir, name, 0o755)
			}, kind + " " + name},
			{kind + ", staged", before(0o755), func(dir string) { run(t, dir, "update-index", "--chmod=-x", name) }, kind + " " + name},
			{kind + ", staged as executable", before(0o644), func(dir string) { run(t, dir, "update-index", "--chmod=+x", name) }, kind + " " + name},
			{kind + ", staged as a link", before(0o644), func(dir string) {
				id, err := git(t.Context(), dir, "rev-parse", ":"+name)
				if err != nil {
					t.Fatal(err)
				}
				run(t, dir, "update-index", "--cacheinfo", "120000,"+id+","+name)
			}, kind + " " + name},
			{kind + ", committed as it was", func(dir string) { before(0o755)(dir); chmod(t, dir, name, 0o644) }, commit, ""},
			{kind + ", committed as an earlier step staged it", func(dir string) {
				before(0o755)(dir)
				run(t, dir, "update-index", "--chmod=-x", name)
			}, func(dir string) { run(t, dir, "commit", "-qm", "x") }, ""},
			{kind + ", committed in a repository without modes", func(dir string) {
				before(0o755)(dir)
				run(t, dir, "config", "core.fileMode", "false")
				chmod(t, dir, name, 0o644)
				write(t, dir, name, "earlier")
				write(t, dir, ".githooks/new", "earlier")
				chmod(t, dir, ".githooks/new", 0o755)
			}, commit, ""},
		})
	}
}

func TestConfigThatIsNotAChange(t *testing.T) {
	testGaps(t, func(dir string) Rules { return protectRules(dir) }, []gap{
		{"included on another branch", func(dir string) {
			write(t, dir, "feat.inc", "[user]\n\tname = f\n")
			run(t, dir, "add", "feat.inc")
			run(t, dir, "commit", "-qm", "inc")
			run(t, dir, "config", "includeIf.onbranch:feature/**.path", "../feat.inc")
		}, func(dir string) { run(t, dir, "switch", "-qc", "feature/x") }, ""},
		{"hooks of another branch", func(dir string) {
			write(t, dir, "feat.inc", "[core]\n\thooksPath = .githooks\n")
			run(t, dir, "add", "feat.inc")
			run(t, dir, "commit", "-qm", "inc")
			run(t, dir, "config", "includeIf.onbranch:feature/**.path", "../feat.inc")
		}, func(dir string) { run(t, dir, "switch", "-qc", "feature/x") }, "control core.hooksPath"},
		{"what Git LFS notes", nil, func(dir string) {
			run(t, dir, "config", "lfs.repositoryformatversion", "0")
			run(t, dir, "config", "lfs.https://localhost/x.access", "basic")
			run(t, dir, "config", "lfs.https://localhost/x.locksverify", "false")
		}, ""},
		{"LFS server", nil, func(dir string) { write(t, dir, ".lfsconfig", "[lfs]\n\turl = http://localhost:1\n") }, "control .lfsconfig"},
	})
}

// husky does what Husky 9 does on every install. The directory ignores itself.
func husky(t *testing.T, dir, hook string) {
	t.Helper()
	run(t, dir, "config", "core.hooksPath", ".husky/_")
	write(t, dir, ".husky/_/.gitignore", "*")
	write(t, dir, ".husky/_/pre-commit", hook)
}

func TestInstallOfHooksInAWorktree(t *testing.T) {
	for _, c := range []struct {
		name string
		call func(tree string)
		want string
	}{
		{"as in the project", func(tree string) { husky(t, tree, "h") }, ""},
		{"another hook", func(tree string) { husky(t, tree, "evil") }, "control .husky/_/pre-commit"},
		{"one more hook", func(tree string) { husky(t, tree, "h"); write(t, tree, ".husky/_/pre-push", "x") }, "control .husky/_/pre-push"},
		{"committed", func(tree string) {
			husky(t, tree, "h")
			run(t, tree, "add", "-f", ".husky/_/pre-commit")
		}, "control .husky/_/pre-commit"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			// An attached repo has its own checkout, outside the project.
			for _, attached := range []bool{false, true} {
				project := guarded(t)
				source := project
				if attached {
					source = guarded(t)
				}
				husky(t, source, "h")
				tree := filepath.Join(project, ".mola", "w")
				run(t, source, "worktree", "add", "-q", "-b", "mola/r/a", tree)
				r := protectRules(project)
				r.Workdir, r.Write = tree, []string{tree}
				if got := changes(t, r, func() { c.call(tree) }); got != c.want {
					t.Errorf("attached %t: got %q, want %q", attached, got, c.want)
				}
			}
		})
	}
	// Once the hooks are there, the same call may not change them.
	dir := guarded(t)
	husky(t, dir, "h")
	if got := changes(t, protectRules(dir), func() { husky(t, dir, "h") }); got != "" {
		t.Fatal(got)
	}
	if got := changes(t, protectRules(dir), func() { husky(t, dir, "x") }); got != "control .husky/_/pre-commit" {
		t.Fatal(got)
	}
}

// Git LFS adds its hooks where they are missing, whoever runs its filter.
func TestHooksOfLFS(t *testing.T) {
	const name = ".husky/_/pre-push"
	lfs := func(dir string) {
		write(t, dir, name, lfsHook("pre-push")[0])
		if err := os.Chmod(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	path := func(dir string) { run(t, dir, "config", "core.hooksPath", ".husky/_") }
	commit := func(dir string) {
		run(t, dir, "add", "-f", name)
		run(t, dir, "commit", "-qm", "x")
	}
	old := func(dir string) {
		lfs(dir)
		write(t, dir, name, lfsHook("pre-push")[2])
		commit(dir)
	}
	plain := func(dir string) {
		write(t, dir, name, lfsHook("pre-push")[2])
		commit(dir)
	}
	for kind, rules := range map[string]func(string) Rules{"control": func(dir string) Rules { return protectRules(dir) }, "protected": func(dir string) Rules {
		r := protectRules(dir, ".husky/**")
		r.Control = nil
		return r
	}} {
		testGaps(t, rules, []gap{
			{kind + ", new", path, lfs, ""},
			{kind + ", committed", path, func(dir string) { lfs(dir); commit(dir) }, ""},
			{kind + ", one more line", path, func(dir string) { lfs(dir); write(t, dir, name, readFile(t, dir+"/"+name)+"x\n") }, kind + " " + name},
			{kind + ", one more line, committed and restored", path, func(dir string) {
				lfs(dir)
				write(t, dir, name, readFile(t, dir+"/"+name)+"x\n")
				commit(dir)
				lfs(dir)
			}, kind + " " + name},
			{kind + ", another name", path, func(dir string) {
				write(t, dir, ".husky/_/post-merge", lfsHook("pre-push")[0])
				if err := os.Chmod(dir+"/.husky/_/post-merge", 0o755); err != nil {
					t.Fatal(err)
				}
			}, kind + " .husky/_/post-merge"},
			{kind + ", in place of another", func(dir string) { path(dir); write(t, dir, name, "x\n") }, lfs, kind + " " + name},
			{kind + ", in place of an older one", func(dir string) { path(dir); old(dir) }, func(dir string) { lfs(dir); commit(dir) }, ""},
			{kind + ", in place of an empty one", func(dir string) { path(dir); lfs(dir); write(t, dir, name, "\n") }, lfs, ""},
			{kind + ", in place of one that isn't executable", func(dir string) { path(dir); plain(dir) }, func(dir string) {
				write(t, dir, name, lfsHook("pre-push")[0])
				run(t, dir, "commit", "-qam", "x")
			}, ""},
			{kind + ", now executable", func(dir string) { path(dir); plain(dir) }, lfs, kind + " " + name},
			{kind + ", now executable, committed and restored", func(dir string) { path(dir); plain(dir) }, func(dir string) {
				lfs(dir)
				commit(dir)
				chmod(t, dir, name, 0o644)
			}, kind + " " + name},
			{kind + ", no longer executable", func(dir string) { path(dir); old(dir) }, func(dir string) {
				lfs(dir)
				chmod(t, dir, name, 0o644)
			}, kind + " " + name},
			{kind + ", in a repository without modes", func(dir string) { path(dir); run(t, dir, "config", "core.fileMode", "false") },
				func(dir string) { lfs(dir); commit(dir) }, ""},
			{kind + ", an older one with one more line", func(dir string) { path(dir); old(dir) }, func(dir string) {
				write(t, dir, name, readFile(t, dir+"/"+name)+"x\n")
			}, kind + " " + name},
			{kind + ", an older one removed", func(dir string) { path(dir); old(dir) }, func(dir string) { run(t, dir, "rm", "-qf", name) }, kind + " " + name},
		})
	}
	testGaps(t, frozenRules, []gap{
		{"frozen, new", path, lfs, ""},
		{"frozen, staged", path, func(dir string) { lfs(dir); run(t, dir, "add", name) }, "frozen " + name},
		{"frozen, in place of an older one", func(dir string) { path(dir); old(dir) }, lfs, ""},
		{"frozen, in place of one that isn't executable", func(dir string) { path(dir); plain(dir) },
			func(dir string) { write(t, dir, name, lfsHook("pre-push")[0]) }, ""},
		{"frozen, now executable", func(dir string) { path(dir); plain(dir) }, lfs, "control " + name},
		{"frozen, in place of an older one, staged", func(dir string) { path(dir); old(dir) }, func(dir string) { lfs(dir); run(t, dir, "add", name) }, "frozen " + name},
		{"frozen, in place of an older one, and hidden", func(dir string) { path(dir); old(dir) }, func(dir string) {
			lfs(dir)
			run(t, dir, "update-index", "--assume-unchanged", name)
		}, "frozen " + name},
	})
}

// Mola has to know the text that the installed Git LFS writes.
func TestTextOfLFSHooks(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git-lfs"); err != nil {
		t.Skip("git-lfs not installed")
	}
	dir := guarded(t)
	run(t, dir, "lfs", "install", "--local")
	for _, name := range lfsHooks {
		if got := readFile(t, dir+"/.git/hooks/"+name); !slices.Contains(lfsHook(name), got) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// The installed Git LFS decides which texts count as its own older ones, and
// what it makes of them.
func TestGitLFSUpdatesItsOldHooks(t *testing.T) {
	if _, err := exec.LookPath("git-lfs"); err != nil {
		t.Skip("git-lfs not installed")
	}
	for _, name := range lfsHooks {
		old := append(lfsHook(name)[1:], "", "\n")
		if name == "pre-push" {
			old = append(old, oldPrePush...)
		}
		for i, text := range old {
			for _, mode := range []os.FileMode{0o644, 0o755} {
				t.Run(fmt.Sprintf("%s %d %o", name, i, mode), func(t *testing.T) {
					t.Parallel()
					dir, hook := guarded(t), ".git/hooks/"+name
					write(t, dir, hook, text)
					chmod(t, dir, hook, mode)
					if got := changes(t, protectRules(dir), func() { run(t, dir, "lfs", "update") }); got != "" {
						t.Error(got)
					}
					if got := readFile(t, dir+"/"+hook); got != lfsHook(name)[0] {
						t.Errorf("Git LFS left %q", got)
					}
				})
			}
		}
	}
}

// Husky's own hooks only start those one directory up, which are in Git.
func TestHooksThatHuskyStarts(t *testing.T) {
	start := func(dir string) {
		husky(t, dir, "h")
		write(t, dir, ".husky/pre-commit", "x\n")
		run(t, dir, "add", ".husky")
		run(t, dir, "commit", "-qm", "hooks")
	}
	testGaps(t, func(dir string) Rules { return protectRules(dir) }, []gap{
		{"new", start, func(dir string) { write(t, dir, ".husky/post-checkout", "x\n") }, "control .husky/post-checkout"},
		{"changed", start, func(dir string) { write(t, dir, ".husky/pre-commit", "y\n") }, "control .husky/pre-commit"},
		{"committed", start, func(dir string) {
			write(t, dir, ".husky/post-checkout", "x\n")
			run(t, dir, "add", ".husky")
			run(t, dir, "commit", "-qm", "x")
			remove(t, dir, ".husky/post-checkout")
		}, "control .husky/post-checkout"},
		{"further down", start, func(dir string) { write(t, dir, ".husky/docs/readme", "x\n") }, ""},
		{"hooks at the top", func(dir string) { run(t, dir, "config", "core.hooksPath", "_") }, func(dir string) { write(t, dir, "main.go", "x\n") }, ""},
	})
	project := guarded(t)
	start(project)
	tree := filepath.Join(project, ".mola", "w")
	run(t, project, "worktree", "add", "-q", "-b", "mola/r/a", tree)
	r := protectRules(project)
	r.Workdir, r.Write = tree, []string{tree}
	if got := changes(t, r, func() { write(t, project, ".husky/post-checkout", "x\n") }); !strings.HasPrefix(got, "control ") || !strings.HasSuffix(got, "/.husky/post-checkout") {
		t.Error(got)
	}
}

// A container can leave files behind that only root can read.
func TestUnreadableFiles(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	lock := func(dir, name string, mode os.FileMode) {
		t.Helper()
		if err := os.Chmod(filepath.Join(dir, name), mode); err != nil {
			t.Fatal(err)
		}
	}
	locked := func(name string) func(dir string) {
		return func(dir string) { write(t, dir, name, "1"); lock(dir, name, 0) }
	}
	rewrite := func(name string) func(dir string) {
		return func(dir string) { lock(dir, name, 0o600); write(t, dir, name, "longer"); lock(dir, name, 0) }
	}
	testGaps(t, frozenRules, []gap{
		{"untracked", locked("root.log"), func(string) {}, ""},
		{"untracked, changed", locked("root.log"), rewrite("root.log"), "frozen root.log"},
		{"untracked, other file changed", locked("root.log"), func(dir string) { write(t, dir, "main.go", "x") }, "frozen main.go"},
		{"tracked", func(dir string) { lock(dir, "main.go", 0) }, func(string) {}, ""},
		{"tracked and changed", locked("main.go"), func(string) {}, ""},
		{"directory", func(dir string) { write(t, dir, "data/x", "1"); lock(dir, "data", 0) }, func(string) {}, ""},
		{"tracked directory", func(dir string) { lock(dir, "deep", 0) }, func(string) {}, ""},
		{"control file", locked(".mcp.json"), func(string) {}, ""},
		{"control directory", func(dir string) { write(t, dir, ".claude/x/y", "1"); lock(dir, ".claude/x", 0) }, func(string) {}, ""},
	})
	testGaps(t, func(dir string) Rules { return protectRules(dir, "**/*_test.go", ".env") }, []gap{
		{"protected", locked("root_test.go"), func(string) {}, ""},
		{"protected, changed", locked("root_test.go"), rewrite("root_test.go"), "protected root_test.go"},
		{"protected, in a locked directory", func(dir string) { lock(dir, "deep", 0) }, func(string) {}, ""},
		{"protected, tracked", locked("main_test.go"), func(string) {}, ""},
		{"protected, made readable and committed", locked("root_test.go"), func(dir string) {
			lock(dir, "root_test.go", 0o600)
			run(t, dir, "add", "root_test.go")
			run(t, dir, "commit", "-qm", "x")
		}, "protected root_test.go"},
	})
}

func TestCommitBelowTheTopWithRelativeDiffs(t *testing.T) {
	dir := guarded(t)
	run(t, dir, "config", "diff.relative", "true")
	r := protectRules(filepath.Join(dir, "deep"), "**/*_test.go")
	if got := changes(t, r, func() {
		write(t, dir, "deep/er/x_test.go", "no\n")
		run(t, dir, "commit", "-qam", "x")
		write(t, dir, "deep/er/x_test.go", "t\n")
	}); got != "protected deep/er/x_test.go" {
		t.Fatal(got)
	}
}

// withSubmodule adds a repository with one commit as the submodule lib.
func withSubmodule(t *testing.T, dir string) {
	t.Helper()
	source := repository(t)
	write(t, source, "s_test.go", "t\n")
	write(t, source, "s.go", "s\n")
	run(t, source, "add", ".")
	run(t, source, "commit", "-qm", "lib")
	run(t, dir, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", source, "lib")
	run(t, dir, "commit", "-qm", "submodule")
}

func TestSubmodulesAreCompared(t *testing.T) {
	bump := func(dir string) {
		write(t, dir, "lib/s_test.go", "no\n")
		run(t, dir+"/lib", "commit", "-qam", "x")
		run(t, dir, "commit", "-qm", "bump", "--", "lib")
	}
	absent := func(dir string) {
		withSubmodule(t, dir)
		run(t, dir, "submodule", "--quiet", "deinit", "-f", "lib")
		run(t, dir, "submodule", "--quiet", "init")
	}
	clean := func(dir string) { withSubmodule(t, dir) }
	for name, pattern := range map[string]string{"by name": "**/*_test.go", "by directory": "lib", "by contents": "lib/**"} {
		testGaps(t, func(dir string) Rules { return protectRules(dir, pattern) }, []gap{
			{name, clean, func(dir string) { write(t, dir, "lib/s_test.go", "no\n"); write(t, dir, "lib/n_test.go", "no\n") },
				"protected lib/n_test.go, protected lib/s_test.go"},
			{name + ", committed before", func(dir string) {
				withSubmodule(t, dir)
				write(t, dir, "lib/s_test.go", "earlier\n")
				run(t, dir+"/lib", "commit", "-qam", "x")
			}, func(dir string) { run(t, dir, "commit", "-qm", "bump", "--", "lib") }, ""},
		})
	}
	testGaps(t, func(dir string) Rules { return protectRules(dir, "**/*_test.go") }, []gap{
		{"bumped, then put back", clean, func(dir string) {
			bump(dir)
			run(t, dir+"/lib", "reset", "-q", "--hard", "HEAD~1")
		}, "protected lib/s_test.go"},
		{"checked out as recorded", absent,
			func(dir string) {
				run(t, dir, "-c", "protocol.file.allow=always", "submodule", "--quiet", "update")
			}, ""},
		{"checked out and changed", absent,
			func(dir string) {
				run(t, dir, "-c", "protocol.file.allow=always", "submodule", "--quiet", "update")
				write(t, dir, "lib/s_test.go", "no\n")
			}, "protected lib/s_test.go"},
	})
	testGaps(t, func(dir string) Rules { return protectRules(dir, "lib") }, []gap{
		{"bumped", clean, func(dir string) {
			bump(dir)
			run(t, dir+"/lib", "reset", "-q", "--hard", "HEAD~1")
		}, "protected lib, protected lib/s_test.go"},
	})
	dirty := func(dir string) { withSubmodule(t, dir); write(t, dir, "lib/s.go", "dirty\n") }
	testGaps(t, frozenRules, []gap{
		{"frozen, already dirty", dirty, func(dir string) { write(t, dir, "lib/s_test.go", "no\n") }, "frozen lib/s_test.go"},
		{"frozen, same file again", dirty, func(dir string) { write(t, dir, "lib/s.go", "again\n") }, "frozen lib/s.go"},
		{"frozen, hidden in the submodule", dirty, func(dir string) {
			write(t, dir, ".git/modules/lib/info/exclude", "evil.go\n")
			write(t, dir, "lib/evil.go", "x")
		}, "frozen .git/modules/lib/info/exclude, frozen lib/evil.go"},
		{"frozen, nothing changed", dirty, func(string) {}, ""},
		{"frozen, new repository", func(dir string) { run(t, dir, "init", "-q", "own"); write(t, dir, "own/a", "1") },
			func(dir string) { write(t, dir, "own/a", "2") }, "frozen own/a"},
	})
}

func TestSubmoduleCommitInAFrozenCheckout(t *testing.T) {
	dir := guarded(t)
	withSubmodule(t, dir)
	write(t, dir, "lib/s.go", "dirty\n")
	got := changes(t, frozenRules(dir), func() { run(t, dir+"/lib", "commit", "-qam", "x") })
	if !strings.Contains(got, "frozen HEAD of "+realPath(dir)+"/lib") {
		t.Fatal(got)
	}
}

// The agent works in the project, and may only read a directory of it.
func TestReadOnlyDirectoryInsideTheWorkdir(t *testing.T) {
	base := func(dir string) {
		write(t, dir, "lib/l", "1\n")
		write(t, dir, "lib/m", "1\n")
		run(t, dir, "add", ".")
		run(t, dir, "commit", "-qm", "lib")
	}
	testGaps(t, func(dir string) Rules {
		r := protectRules(dir)
		r.Frozen = []Frozen{{Dir: filepath.Join(dir, "lib")}}
		return r
	}, []gap{
		{"other work", base, func(dir string) { write(t, dir, "main.go", "x\n"); run(t, dir, "commit", "-qam", "x") }, ""},
		{"changed", base, func(dir string) { write(t, dir, "lib/l", "2\n") }, "frozen lib/l"},
		{"new", base, func(dir string) { write(t, dir, "lib/n", "2\n") }, "frozen lib/n"},
		{"committed", base, func(dir string) { write(t, dir, "lib/l", "2\n"); run(t, dir, "commit", "-qam", "x") }, "frozen lib/l"},
		{"committed and restored", base, func(dir string) {
			write(t, dir, "lib/l", "2\n")
			os.Remove(filepath.Join(dir, "lib/m"))
			run(t, dir, "commit", "-qam", "x")
			write(t, dir, "lib/l", "1\n")
			write(t, dir, "lib/m", "1\n")
		}, "frozen lib/l, frozen lib/m"},
		{"staged and restored", base, func(dir string) {
			write(t, dir, "lib/l", "2\n")
			run(t, dir, "add", "lib")
			write(t, dir, "lib/l", "1\n")
		}, "frozen lib/l"},
		{"committed as it was", func(dir string) { base(dir); write(t, dir, "lib/l", "earlier\n"); write(t, dir, "lib/n", "earlier\n") },
			func(dir string) { run(t, dir, "add", "."); run(t, dir, "commit", "-qm", "x") }, ""},
	})
}

func TestSnapshotOfASHA256Repository(t *testing.T) {
	dir := t.TempDir()
	run(t, dir, "init", "-q", "--object-format=sha256")
	write(t, dir, "a_test.go", "1")
	run(t, dir, "add", ".")
	run(t, dir, "commit", "-qm", "x")
	write(t, dir, "a_test.go", "2")
	if err := os.Symlink("nowhere", filepath.Join(dir, "l_test.go")); err != nil {
		t.Fatal(err)
	}
	if got := changes(t, protectRules(dir, "*_test.go"), func() { run(t, dir, "add", "."); run(t, dir, "commit", "-qm", "x") }); got != "" {
		t.Fatal(got)
	}
}

func TestPathTypedInAnotherCase(t *testing.T) {
	dir := guarded(t)
	project := filepath.Join(dir, "Project")
	write(t, dir, "Project/mola.yaml", "a: 1\n")
	run(t, dir, "add", ".")
	run(t, dir, "commit", "-qm", "x")
	other := filepath.Join(dir, "pROJECT")
	if _, err := os.Stat(other); err != nil {
		t.Skip("the disk tells upper and lower case apart")
	}
	if got := realPath(other); got != realPath(project) {
		t.Fatalf("%s is not %s", got, realPath(project))
	}
	if !Within(project, filepath.Join(other, "new", "file")) {
		t.Fatal("not within")
	}
	if got := changes(t, protectRules(other), func() {
		write(t, project, "mola.yaml", "a: 2\n")
		run(t, project, "commit", "-qam", "x")
		write(t, project, "mola.yaml", "a: 1\n")
	}); got != "control Project/mola.yaml" {
		t.Fatal(got)
	}
}

// Git takes what all pathspecs have in common off each path that it compares, so
// patterns of every shape have to work next to the directories that are left out.
func TestPatternsThatShareADirectory(t *testing.T) {
	for _, state := range []string{".mola", "s", "a-long-name-for-state", "app/.mola", "app/s"} {
		for _, c := range []struct {
			workdir  string // in the checkout
			patterns []string
		}{
			{".", []string{"tests/**"}},
			{".", []string{"tests/*.sh"}},
			{".", []string{"tests/run.sh"}},
			{".", []string{"tests/run.sh", "tests/deep/**"}},
			{".", []string{"tests/"}},
			{".", []string{"**/run.sh"}},
			{".", []string{"tests/run.sh", "other/*"}},
			{"app", []string{"tests/**"}},
			{"app", []string{"tests/run.sh"}},
			{"app", []string{"tests/r*", "tests/deep/*"}},
			{"app", []string{"**/*.sh"}},
		} {
			t.Run(state+" "+c.workdir+" "+strings.Join(c.patterns, " "), func(t *testing.T) {
				t.Parallel()
				dir := repository(t)
				work := filepath.Join(dir, c.workdir)
				for _, name := range []string{"tests/run.sh", "tests/deep/a", "tests/.claude/worktrees/w/run.sh", "main.go"} {
					write(t, work, name, "old\n")
				}
				write(t, dir, state+"/run.sh", "old\n")
				run(t, dir, "add", "-f", ".")
				run(t, dir, "commit", "-qm", "x")
				r := Rules{Project: work, Workdir: work, State: filepath.Join(dir, state), Write: []string{work}, Protect: c.patterns}
				if got := changes(t, r, func() { write(t, work, "main.go", "new\n") }); got != "" {
					t.Error(got)
				}
				want := "protected " + filepath.Join(c.workdir, "tests/run.sh")
				if got := changes(t, r, func() {
					write(t, work, "tests/run.sh", "new\n")
					write(t, work, "tests/.claude/worktrees/w/run.sh", "new\n")
					write(t, dir, state+"/run.sh", "new\n")
				}); got != want {
					t.Errorf("got %q, want %q", got, want)
				}
				// The commit has the change, and the file doesn't.
				if got := changes(t, r, func() {
					write(t, work, "tests/run.sh", "newer\n")
					run(t, dir, "commit", "-qam", "x")
					write(t, work, "tests/run.sh", "new\n")
				}); got != want {
					t.Errorf("committed: got %q, want %q", got, want)
				}
			})
		}
	}
}

func TestPatternsThatNameADirectory(t *testing.T) {
	for _, c := range []struct {
		pattern string
		inside  bool // what is in the directory counts
	}{
		{"tests/fixtures", true}, {"tests/fixtures/", true}, {"**/fixtures", true}, {"**/fixtures/", true},
		{"tests/fix*", true}, {"tests/*/", true}, {"tests/**/", true}, {"tests/**", true}, {"*/fixtures", true},
		{"tests/*", false}, {"*", false}, {"tests/*.json", false}, {"other", false},
	} {
		t.Run(c.pattern, func(t *testing.T) {
			t.Parallel()
			dir := guarded(t)
			write(t, dir, "tests/fixtures/deep/data.json", "old\n")
			run(t, dir, "add", ".")
			run(t, dir, "commit", "-qm", "x")
			r := Rules{Project: dir, Workdir: dir, State: filepath.Join(dir, ".mola"), Write: []string{dir}, Protect: []string{c.pattern}}
			want := ""
			if c.inside {
				want = "protected tests/fixtures/deep/data.json, protected tests/fixtures/new"
			}
			if got := changes(t, r, func() {
				write(t, dir, "tests/fixtures/deep/data.json", "new\n")
				write(t, dir, "tests/fixtures/new", "x")
			}); got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

// The same for a read-only directory, which is one pathspec, and for a project
// that is a directory of its checkout. A tracked file that Git was told to take
// as unchanged and a submodule show only in the listing.
func TestDirectoriesNextToTheState(t *testing.T) {
	for _, state := range []string{".mola", "s", "a-long-name-for-state", "packages/.mola"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			dir, source := guarded(t), guarded(t)
			write(t, dir, "packages/lib/l", "old\n")
			run(t, dir, "add", ".")
			run(t, dir, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", source, "packages/dep")
			run(t, dir, "commit", "-qm", "x")
			packages := filepath.Join(dir, "packages")
			r := Rules{Project: dir, Workdir: dir, State: filepath.Join(dir, state), Write: []string{dir},
				Frozen: []Frozen{{Dir: filepath.Join(packages, "lib")}}}
			if got := changes(t, r, func() {
				run(t, dir, "update-index", "--assume-unchanged", "packages/lib/l")
				write(t, dir, "packages/lib/l", "new\n")
				write(t, dir, "packages/lib/new", "x")
			}); got != "frozen packages/lib/l, frozen packages/lib/new" {
				t.Error(got)
			}
			r = Rules{Project: packages, Workdir: packages, State: r.State, Write: []string{packages}, Protect: []string{"**/*_test.go"}}
			if got := changes(t, r, func() { write(t, dir, "packages/dep/main_test.go", "new\n") }); got != "protected packages/dep/main_test.go" {
				t.Error(got)
			}
		})
	}
}

func TestPatternsBelowADirectory(t *testing.T) {
	for _, c := range []struct {
		pattern, dir string
		want         []string
	}{
		{"**/*_test.go", "lib", []string{"**/*_test.go"}},
		{"lib", "lib", []string{"**"}},
		{"lib/", "lib", []string{"**"}},
		{"lib", "lib/deep", []string{"**"}},
		{"lib/**", "lib", []string{"**"}},
		{"lib/*.go", "lib", []string{"*.go"}},
		{"l?b/[!x]/a", "lib/y", []string{"a"}},
		{"l?b/[!x]/a", "lib/x", nil},
		{"*_test.go", "lib", nil},
		{"a/**/b/*", "a/x/b", []string{"*", "**/b/*"}},
		{"other/**", "lib", nil},
	} {
		got := patternsBelow([]string{c.pattern}, c.dir)
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s below %s: %q, want %q", c.pattern, c.dir, got, c.want)
		}
	}
}
