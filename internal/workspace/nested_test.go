package workspace

import (
	"os"
	"path/filepath"
	"testing"
)

// clone puts a repository with one commit in dir, with or without history.
func clone(t *testing.T, dir, name string) {
	t.Helper()
	source := repository(t)
	write(t, source, "s_test.go", "t\n")
	write(t, source, "s.go", "s\n")
	run(t, source, "add", ".")
	run(t, source, "commit", "-qm", "dep")
	run(t, dir, "clone", "-q", source, name)
}

func remove(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
}

// nestedRules leave out Git config, which git submodule changes.
func nestedRules(pattern string) func(dir string) Rules {
	return func(dir string) Rules {
		r := protectRules(dir, pattern)
		r.Control = nil
		return r
	}
}

const (
	matching = "**/*_test.go" // there is one in each nested repository
	nothing  = "**/*.snap"
)

// Cleaning a build directory, or fetching a dependency again, is ordinary work.
func TestNestedCloneThatDisappears(t *testing.T) {
	const ignored, untracked = ".build/checkouts/dep", "vendor/dep"
	for _, at := range []string{ignored, untracked} {
		before := func(dir string) {
			write(t, dir, ".gitignore", ".build/\n")
			clone(t, dir, at)
			clone(t, dir, at+"/deeper")
		}
		gone := "protected " + at + "/deeper/s_test.go, protected " + at + "/s_test.go"
		again := func(dir string) {
			remove(t, dir, at)
			clone(t, dir, at)
			clone(t, dir, at+"/deeper")
			run(t, dir+"/"+at, "commit", "-qm", "other history", "--amend", "--date=2001-01-01T00:00:00Z")
		}
		onlyGit := func(dir string) { remove(t, dir, at+"/.git"); remove(t, dir, at+"/deeper/.git") }
		testGaps(t, nestedRules(matching), []gap{
			{at + " deleted", before, func(dir string) { remove(t, dir, at) }, gone},
			{at + " cloned again", before, again, ""},
			{at + " cloned again, different", before, func(dir string) { again(dir); write(t, dir, at+"/s_test.go", "no\n") }, "protected " + at + "/s_test.go"},
			{at + " without .git", before, onlyGit, ""},
			{at + " without .git, changed", before, func(dir string) { onlyGit(dir); write(t, dir, at+"/s_test.go", "no\n") }, "protected " + at + "/s_test.go"},
		})
		testGaps(t, nestedRules(nothing), []gap{
			{at + " deleted, no match", before, func(dir string) { remove(t, dir, at) }, ""},
			{at + " cloned again, no match", before, again, ""},
			{at + " without .git, no match", before, onlyGit, ""},
		})
	}
}

func TestSubmoduleThatDisappears(t *testing.T) {
	before := func(dir string) {
		run(t, dir, "branch", "old")
		withSubmodule(t, dir)
	}
	deinit := func(dir string) { run(t, dir, "submodule", "--quiet", "deinit", "-f", "lib") }
	const gone = "protected lib/s_test.go"
	for _, c := range []struct {
		name   string
		during func(dir string)
		want   string
	}{
		{"deinit", deinit, gone},
		{"deleted with its repository", func(dir string) { remove(t, dir, "lib"); remove(t, dir, ".git/modules/lib") }, gone},
		{"git rm", func(dir string) { run(t, dir, "rm", "-q", "lib"); run(t, dir, "commit", "-qm", "x") }, gone},
		{"other branch", func(dir string) { run(t, dir, "switch", "-q", "old") }, ""}, // Git leaves the directory
		{"other branch, all of it", func(dir string) { run(t, dir, "switch", "-q", "--recurse-submodules", "old") }, gone},
		{"checked out again", func(dir string) {
			deinit(dir)
			run(t, dir, "-c", "protocol.file.allow=always", "submodule", "--quiet", "update", "--init")
		}, ""},
	} {
		testGaps(t, nestedRules(matching), []gap{{c.name, before, c.during, c.want}})
		testGaps(t, nestedRules(nothing), []gap{{c.name + ", no match", before, c.during, ""}})
		testGaps(t, nestedRules("lib/s.go"), []gap{{c.name + ", other file", before, func(dir string) {
			c.during(dir)
			write(t, dir, "main_test.go", "allowed\n")
		}, map[string]string{gone: "protected lib/s.go"}[c.want]}})
	}
	// Nobody can tell any more what is in the commit.
	testGaps(t, nestedRules(matching), []gap{{"bumped, then removed", before, func(dir string) {
		write(t, dir, "lib/s_test.go", "no\n")
		run(t, dir+"/lib", "commit", "-qam", "x")
		run(t, dir, "commit", "-qm", "bump", "--", "lib")
		run(t, dir, "submodule", "--quiet", "deinit", "-f", "lib")
	}, "protected lib, protected lib/s_test.go"}})
}
