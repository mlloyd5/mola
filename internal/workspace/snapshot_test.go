package workspace

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func write(t *testing.T, root, name, text string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	args = append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)
	if _, err := command(t.Context(), dir, Git, args...); err != nil {
		t.Fatal(err)
	}
}

// guarded is a project with something of every kind that a snapshot covers.
func guarded(t *testing.T) string {
	t.Helper()
	dir := repository(t)
	for name, text := range map[string]string{
		".gitignore": ".mola/\n.env\nsettings.local.json\n", "mola.yaml": "a: 1\n", "flows/f.yaml": "x\n",
		"main.go": "m\n", "main_test.go": "t\n", "deep/er/x_test.go": "t\n", ".claude/settings.json": "{}\n",
	} {
		write(t, dir, name, text)
	}
	run(t, dir, "add", ".")
	run(t, dir, "commit", "-qm", "all")
	run(t, dir, "branch", "-M", "main")
	write(t, dir, "dirty.go", "before\n")
	write(t, dir, ".env", "K=1\n")
	return dir
}

func changes(t *testing.T, r Rules, call func()) string {
	t.Helper()
	s, err := Take(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	call()
	found, err := s.Changes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range found {
		out = append(out, c.Kind+" "+c.Path)
	}
	return strings.Join(out, ", ")
}

func TestSnapshotOfACheckoutThatMustStay(t *testing.T) {
	for _, c := range []struct {
		name string
		call func(dir string)
		want string
	}{
		{"nothing", func(string) {}, ""},
		{"same content", func(dir string) { write(t, dir, "main.go", "m\n"); write(t, dir, "dirty.go", "before\n") }, ""},
		{"tracked file", func(dir string) { write(t, dir, "main.go", "changed\n") }, "frozen main.go"},
		{"already changed file", func(dir string) { write(t, dir, "dirty.go", "after\n") }, "frozen dirty.go"},
		{"new file", func(dir string) { write(t, dir, "new.go", "n\n") }, "frozen new.go"},
		{"deleted file", func(dir string) { os.Remove(filepath.Join(dir, "main.go")) }, "frozen main.go"},
		{"staged only", func(dir string) { run(t, dir, "add", "dirty.go") }, "frozen dirty.go"},
		{"commit", func(dir string) {
			write(t, dir, "main.go", "c\n")
			run(t, dir, "commit", "-qam", "c")
		}, "frozen HEAD, frozen refs/heads/main"},
		{"empty commit elsewhere", func(dir string) { run(t, dir, "branch", "other") }, "frozen refs/heads/other"},
		{"same commit, other branch", func(dir string) { run(t, dir, "switch", "-qc", "mola/r/x") }, "frozen HEAD"},
		// Written by Mola, by Claude Code's own worktrees and by a fetch.
		{"not the agent", func(dir string) {
			write(t, dir, "state/mola.db", "db")
			write(t, dir, ".claude/worktrees/w/main_test.go", "x")
			run(t, dir, "branch", "mola/other-run/x")
			run(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
		}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := guarded(t)
			r := Rules{Project: dir, Workdir: dir, State: filepath.Join(dir, "state"), Protect: []string{"**/*_test.go"},
				Frozen: []Frozen{{Dir: dir, Whole: true, Refs: true}}}
			if got := changes(t, r, func() { c.call(dir) }); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestSnapshotOfControlAndProtectedFiles(t *testing.T) {
	for _, c := range []struct {
		name string
		call func(dir string)
		want string
	}{
		{"allowed work", func(dir string) {
			write(t, dir, "main.go", "changed\n")
			run(t, dir, "switch", "-qc", "topic")
			run(t, dir, "commit", "-qam", "work")
			run(t, dir, "config", "branch.topic.remote", "origin")
		}, ""},
		{"config", func(dir string) { write(t, dir, "mola.yaml", "a: 2\n") }, "control mola.yaml"},
		{"flow", func(dir string) { write(t, dir, "flows/new.yaml", "x") }, "control flows/new.yaml"},
		{"ignored agent settings", func(dir string) { write(t, dir, ".claude/settings.local.json", "{}") }, "control .claude/settings.local.json"},
		{"MCP servers", func(dir string) { write(t, dir, ".mcp.json", "{}") }, "control .mcp.json"},
		{"Git hook", func(dir string) { write(t, dir, ".git/hooks/pre-commit", "x") }, "control .git/hooks/pre-commit"},
		{"Git config", func(dir string) { run(t, dir, "config", "core.hooksPath", "/tmp/x") }, "control .git/config, control core.hooksPath"},
		{"test", func(dir string) { write(t, dir, "deep/er/x_test.go", "no\n") }, "protected deep/er/x_test.go"},
		{"new test", func(dir string) { write(t, dir, "new/y_test.go", "no\n") }, "protected new/y_test.go"},
		{"ignored file", func(dir string) { write(t, dir, ".env", "K=2\n") }, "protected .env"},
		{"committed test", func(dir string) {
			write(t, dir, "main_test.go", "no\n")
			run(t, dir, "commit", "-qam", "x")
		}, "protected main_test.go"},
		// The working tree looks as it did, but the commit doesn't.
		{"test restored after the commit", func(dir string) {
			write(t, dir, "main_test.go", "no\n")
			run(t, dir, "rm", "-q", "--cached", "mola.yaml")
			run(t, dir, "commit", "-qam", "x")
			write(t, dir, "main_test.go", "t\n")
		}, "protected main_test.go, control mola.yaml"},
		{"hidden from git status", func(dir string) {
			run(t, dir, "update-index", "--assume-unchanged", "main_test.go")
			write(t, dir, "main_test.go", "no\n")
		}, "protected main_test.go"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := guarded(t)
			r := Rules{Project: dir, Workdir: dir, State: filepath.Join(dir, ".mola"), Write: []string{dir},
				Control: []string{"mola.yaml", "flows"}, Protect: []string{"**/*_test.go", ".env"}}
			if got := changes(t, r, func() { c.call(dir) }); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// An earlier step may have written the tests that this agent only commits.
func TestCommittingWhatWasThereIsNotAChange(t *testing.T) {
	dir := guarded(t)
	write(t, dir, "main_test.go", "written earlier\n")
	write(t, dir, "new_test.go", "written earlier\n")
	r := Rules{Project: dir, Workdir: dir, Write: []string{dir}, Protect: []string{"*_test.go"}}
	if got := changes(t, r, func() { run(t, dir, "add", "."); run(t, dir, "commit", "-qm", "x") }); got != "" {
		t.Fatal(got)
	}
}

func TestSnapshotOfAWorktree(t *testing.T) {
	dir := guarded(t)
	tree := filepath.Join(dir, ".mola", "runs", "r", "worktrees", "a")
	run(t, dir, "worktree", "add", "-q", "-b", "mola/r/a", tree)
	r := Rules{Project: dir, Workdir: tree, State: filepath.Join(dir, ".mola"), Write: []string{tree}, Control: []string{"mola.yaml"},
		Frozen: []Frozen{{Dir: dir, Whole: true}}}
	real := realPath(dir)
	got := changes(t, r, func() {
		write(t, tree, "main.go", "fine\n")
		run(t, tree, "commit", "-qam", "fine")
		write(t, tree, "mola.yaml", "a: 3\n")
		write(t, dir, "main.go", "stray\n")
		write(t, dir, ".codex/config.toml", "x")
	})
	want := []string{"control mola.yaml", "control " + real + "/.codex/config.toml", "frozen " + real + "/main.go"}
	have := strings.Split(got, ", ")
	slices.Sort(have)
	slices.Sort(want)
	if !slices.Equal(have, want) {
		t.Fatalf("got  %q\nwant %q", have, want)
	}
}

// A read-only directory can hold, or sit in, one the agent may change.
func TestFrozenAndWritableInOneRepository(t *testing.T) {
	dir := guarded(t)
	r := Rules{Project: dir, Workdir: filepath.Join(dir, "app"), Write: []string{filepath.Join(dir, "app")},
		Frozen: []Frozen{{Dir: filepath.Join(dir, "lib")}, {Dir: dir, Whole: true, Refs: true}}}
	write(t, dir, "app/a", "1")
	write(t, dir, "lib/l", "1")
	run(t, dir, "add", ".")
	run(t, dir, "commit", "-qm", "x")
	if got := changes(t, r, func() {
		write(t, dir, "app/a", "2")
		run(t, dir, "commit", "-qam", "app")
	}); got != "" {
		t.Fatal(got)
	}
	if got := changes(t, r, func() { write(t, dir, "lib/l", "2") }); got != "frozen lib/l" {
		t.Fatal(got)
	}
}

func TestSnapshotOutsideGit(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "mola.yaml", "a")
	r := Rules{Project: dir, Workdir: dir, Control: []string{"mola.yaml"}, Frozen: []Frozen{{Dir: dir, Whole: true}}}
	if got := changes(t, r, func() { write(t, dir, "x", "x"); write(t, dir, "mola.yaml", "b") }); got != "control mola.yaml" {
		t.Fatal(got)
	}
	r.Protect = []string{"*"}
	if _, err := Take(t.Context(), r); err == nil || !strings.Contains(err.Error(), "not in one") {
		t.Fatal(err)
	}
}

// attached is a plain directory next to a project outside Git, with a
// repository in it. The rules let nothing in there change.
func attached(t *testing.T) (docs string, r Rules) {
	t.Helper()
	top := t.TempDir()
	docs = filepath.Join(top, "docs")
	for _, name := range []string{"docs/a.md", "docs/sub/b.md", "outside/x", "project/mola.yaml"} {
		write(t, top, name, "old\n")
	}
	link(t, "a.md", docs, "link")
	link(t, "../outside", docs, "out")
	if err := os.Rename(guarded(t), filepath.Join(docs, "repo")); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(top, "project")
	return docs, Rules{Project: project, Workdir: project, State: filepath.Join(project, ".mola"), Write: []string{project},
		Control: []string{"mola.yaml"}, Frozen: []Frozen{{Dir: docs, Refs: true}}}
}

func TestAttachedDirectoryOutsideGit(t *testing.T) {
	for _, c := range []struct {
		name string
		call func(dir string)
		want string // with paths in the directory
	}{
		{"nothing", func(string) {}, ""},
		{"changed", func(dir string) { write(t, dir, "a.md", "new, and longer\n") }, "frozen a.md"},
		{"changed, with the old size and time", func(dir string) {
			path := filepath.Join(dir, "sub/b.md")
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			write(t, dir, "sub/b.md", "new\n")
			if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
		}, "frozen sub/b.md"},
		{"new", func(dir string) { write(t, dir, "sub/new.md", "x") }, "frozen sub/new.md"},
		{"new directory", func(dir string) { os.Mkdir(filepath.Join(dir, "new"), 0o755) }, "frozen new"},
		{"deleted", func(dir string) { os.Remove(filepath.Join(dir, "a.md")) }, "frozen a.md"},
		{"mode", func(dir string) { os.Chmod(filepath.Join(dir, "a.md"), 0o755) }, "frozen a.md"},
		{"closed directory", func(dir string) { os.Chmod(filepath.Join(dir, "sub"), 0) }, "frozen sub, frozen sub/b.md"},
		{"link", func(dir string) { os.Remove(filepath.Join(dir, "link")); link(t, "sub/b.md", dir, "link") }, "frozen link"},
		{"what a link leads to", func(dir string) { write(t, dir, "../outside/x", "new\n") }, ""},
		{"read", func(dir string) {
			readFile(t, filepath.Join(dir, "a.md"))
			if err := os.Link(filepath.Join(dir, "a.md"), filepath.Join(dir, "../outside/copy")); err != nil {
				t.Fatal(err)
			}
			write(t, dir, ".DS_Store", "x")
			// As macOS does for an app that opens the file. Elsewhere this fails.
			unix.Setxattr(filepath.Join(dir, "sub/b.md"), "com.apple.lastuseddate#PS", []byte("0123456789abcdef"), 0)
		}, ""},
		{"repository", func(dir string) { write(t, dir, "repo/main.go", "new\n") }, "frozen repo/main.go"},
		{"commit there", func(dir string) { run(t, dir+"/repo", "commit", "-qm", "x", "--allow-empty") }, "frozen HEAD of repo, frozen refs/heads/main of repo"},
		{"hook there", func(dir string) { write(t, dir, "repo/.git/hooks/pre-commit", "x") }, "control repo/.git/hooks/pre-commit"},
		{"ignored there", func(dir string) { write(t, dir, "repo/.env", "K=2\n") }, ""},
		{"git status there", func(dir string) { write(t, dir, "repo/main.go", "m\n"); run(t, dir+"/repo", "status") }, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir, r := attached(t)
			t.Cleanup(func() { unlock(dir) })
			got := changes(t, r, func() { c.call(dir) })
			if got = strings.ReplaceAll(got, realPath(dir)+"/", ""); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// An attached directory can hold the project, the state directory and the
// worktree that the agent works in.
func TestAttachedDirectoryAroundTheProject(t *testing.T) {
	top := t.TempDir()
	dir := filepath.Join(top, "project")
	if err := os.Rename(guarded(t), dir); err != nil {
		t.Fatal(err)
	}
	write(t, top, "notes.md", "old\n")
	state := filepath.Join(top, "state")
	tree := filepath.Join(state, "w")
	run(t, dir, "worktree", "add", "-q", "-b", "mola/r/a", tree)
	work := func(workdir string) func() {
		return func() {
			write(t, state, "mola.db", "x")
			write(t, workdir, "main.go", "work\n")
			run(t, workdir, "commit", "-qam", "work")
		}
	}
	for _, workdir := range []string{dir, tree} {
		r := Rules{Project: dir, Workdir: workdir, State: state, Write: []string{workdir}, Control: []string{"mola.yaml"}, Frozen: []Frozen{{Dir: top}}}
		if got := changes(t, r, work(workdir)); got != "" {
			t.Error(got)
		}
		if got := changes(t, r, func() { write(t, top, "notes.md", workdir) }); got != "frozen "+realPath(top)+"/notes.md" {
			t.Error(got)
		}
	}
	// From the worktree, the project's own checkout must stay too.
	r := Rules{Project: dir, Workdir: tree, State: state, Write: []string{tree}, Frozen: []Frozen{{Dir: top}}}
	if got := changes(t, r, func() { write(t, dir, "main.go", "stray\n") }); got != "frozen "+realPath(dir)+"/main.go" {
		t.Error(got)
	}
}

func TestAttachedDirectoryThatCannotBeCompared(t *testing.T) {
	refused := func(r Rules, want string) {
		t.Helper()
		if _, err := Take(t.Context(), r); err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "Put it in Git, or leave it out") {
			t.Fatal(err)
		}
	}
	dir, r := attached(t)
	files, repos := maxPlain, maxPlainRepos
	defer func() { maxPlain, maxPlainRepos = files, repos }()
	maxPlain = 6 // the directory, one in it, two files and two links
	if got := changes(t, r, func() {}); got != "" {
		t.Fatal(got)
	}
	// What the call adds doesn't stop the comparison.
	if got := changes(t, r, func() { write(t, dir, "new", "x") }); got != "frozen "+realPath(dir)+"/new" {
		t.Fatal(got)
	}
	refused(r, "more than 6 files")
	maxPlain, maxPlainRepos = files, 0
	refused(r, "more than 0 repositories")
	maxPlainRepos = repos
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	defer unlock(dir)
	os.Chmod(filepath.Join(dir, "sub"), 0)
	refused(r, "permission denied")
}

func TestFirstCommitCanBreakProtection(t *testing.T) {
	dir := t.TempDir()
	run(t, dir, "init", "-q")
	write(t, dir, "a_test.go", "1")
	r := Rules{Project: dir, Workdir: dir, Write: []string{dir}, Protect: []string{"*_test.go"}}
	if got := changes(t, r, func() {
		write(t, dir, "a_test.go", "2")
		run(t, dir, "add", ".")
		run(t, dir, "commit", "-qm", "first")
		write(t, dir, "a_test.go", "1")
	}); got != "protected a_test.go" {
		t.Fatal(got)
	}
}

func TestGuidance(t *testing.T) {
	dir := repository(t)
	want := func(name, part string) {
		t.Helper()
		gotName, text, err := Guidance(t.Context(), dir)
		if err != nil || gotName != name || !strings.Contains(text, part) || len(text) > maxGuidance+100 {
			t.Fatalf("%q %.80q %v", gotName, text, err)
		}
	}
	want("", "")
	write(t, dir, "AGENTS.md", "agents file")
	want("", "") // not committed
	run(t, dir, "add", ".")
	run(t, dir, "commit", "-qm", "x")
	want("AGENTS.md", "agents file")
	write(t, dir, "CLAUDE.md", "@AGENTS.md\n")
	run(t, dir, "add", ".")
	run(t, dir, "commit", "-qm", "x")
	want("AGENTS.md", "agents file")
	os.Remove(filepath.Join(dir, "CLAUDE.md"))
	if err := os.Symlink("AGENTS.md", filepath.Join(dir, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "add", ".")
	run(t, dir, "commit", "-qm", "x")
	want("CLAUDE.md", "agents file")
	os.Remove(filepath.Join(dir, "CLAUDE.md"))
	write(t, dir, "CLAUDE.md", strings.Repeat("é", maxGuidance))
	run(t, dir, "commit", "-qam", "x")
	want("CLAUDE.md", "[cut by Mola after 32 KB]")
	if name, _, err := Guidance(t.Context(), t.TempDir()); name != "" || err != nil {
		t.Fatal(name, err)
	}
}
