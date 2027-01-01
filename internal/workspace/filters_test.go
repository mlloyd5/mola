package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// filterFiles gives the repository at dir a clean filter that runs program,
// and a file that Git has to read to know whether it changed.
func filterFiles(t *testing.T, dir, program string) {
	t.Helper()
	run(t, dir, "config", "filter.a=b.clean", program)
	run(t, dir, "config", "filter.a=b.required", "true")
	write(t, dir, ".git/info/attributes", "* filter=a=b\n")
	write(t, dir, "s_test.go", "edited\n")
}

// Mola's Git runs outside the agent's limits, so it must not run a program that
// the agent put in a repository's config.
func TestFiltersFromTheCallDontRun(t *testing.T) {
	for _, c := range []struct {
		name          string
		nested        bool
		before, after func(dir, program string)
	}{
		{"new repository", true, nil, func(dir, program string) {
			clone(t, dir, "dep")
			filterFiles(t, dir+"/dep", program)
			run(t, dir, "add", "-N", "dep")
		}},
		{"nested repository", true, func(dir, _ string) { clone(t, dir, "dep") }, func(dir, program string) { filterFiles(t, dir+"/dep", program) }},
		{"submodule", true, func(dir, _ string) { withSubmodule(t, dir) }, func(dir, program string) {
			run(t, dir+"/lib", "config", "filter.x.process", program)
			write(t, dir, "lib/.gitattributes", "* filter=x\n")
			write(t, dir, "lib/s_test.go", "edited\n")
		}},
		{"the checkout itself", false, nil, func(dir, program string) {
			filterFiles(t, dir, program)
			write(t, dir, "main_test.go", "edited\n")
		}},
		{"a filter that was there", false, func(dir, _ string) { filterFiles(t, dir, "cat") }, func(dir, program string) { filterFiles(t, dir, program) }},
	} {
		for kind, rules := range map[string]func(string) Rules{"frozen": frozenRules, "protected": func(dir string) Rules { return protectRules(dir, "**/*_test.go") }} {
			t.Run(c.name+"/"+kind, func(t *testing.T) {
				dir, ran := guarded(t), filepath.Join(t.TempDir(), "ran")
				program := "touch '" + ran + "'; cat"
				if c.before != nil {
					c.before(dir, program)
				}
				got := changes(t, rules(dir), func() { c.after(dir, program) })
				if !strings.Contains(got, "_test.go") && !strings.Contains(got, "config") {
					t.Error("missed the changes:", got)
				}
				// Revision has no snapshot to go by, and trusts the checkout's own.
				if c.nested {
					if _, _, err := Revision(t.Context(), dir, ""); err != nil {
						t.Error(err)
					}
				}
				if _, err := os.Stat(ran); err == nil {
					t.Error("the filter ran")
				}
			})
		}
	}
}

// A filter that the owner set up before the call does run, since Git's IDs
// depend on it, but without the credentials that Mola was started with.
func TestFiltersFromBeforeTheCallRun(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-secret")
	t.Setenv("PLAIN", "seen")
	dir, seen := guarded(t), filepath.Join(t.TempDir(), "env")
	filterFiles(t, dir, "env >> '"+seen+"'; tr a-z A-Z")
	got := changes(t, protectRules(dir, "s_test.go"), func() {
		run(t, dir, "add", "s_test.go")
		run(t, dir, "commit", "-qm", "as it was")
	})
	if got != "" {
		t.Error(got)
	}
	os.Remove(seen)
	write(t, dir, "s_test.go", "edible\n") // as long as it was, or Git needn't read it
	if _, dirty, err := Revision(t.Context(), dir, ""); err != nil || !dirty {
		t.Error(dirty, err)
	}
	env, err := os.ReadFile(seen)
	if err != nil || !strings.Contains(string(env), "PLAIN=seen") || strings.Contains(string(env), "sk-secret") {
		t.Errorf("%s %v", env, err)
	}
}

// Two repositories can use one name for different filters.
func TestFiltersArePerRepository(t *testing.T) {
	t.Parallel()
	dir, lib := guarded(t), guarded(t)
	filterFiles(t, dir, "tr a-z A-Z")
	filterFiles(t, lib, "tr a-z b-za")
	rules := protectRules(dir, "s_test.go")
	rules.Frozen = []Frozen{{Dir: lib, Whole: true}}
	call := func() { run(t, dir, "add", "s_test.go"); run(t, dir, "commit", "-qm", "as it was") }
	if got := changes(t, rules, call); got != "" {
		t.Error(got)
	}
	ctx := (&Trust{}).Begin(t.Context(), true, dir, lib)
	for repo, program := range map[string]string{dir: "tr a-z A-Z", lib: "tr a-z b-za"} {
		run(t, repo, "config", "filter.a=b.clean", "cat")
		if c, err := findCheckout(ctx, repo); err != nil {
			t.Error(err)
		} else if env, off, err := c.overrides(ctx, "clean"); err != nil || len(off) > 0 || !strings.HasSuffix(env[1], "="+program) {
			t.Error("another filter runs:", env, err)
		}
	}
}

// Files changed in a submodule still count as uncommitted.
func TestRevisionLooksInSubmodules(t *testing.T) {
	dir := repository(t)
	withSubmodule(t, dir)
	if _, dirty, err := Revision(t.Context(), dir, ""); err != nil || dirty {
		t.Fatal(dirty, err)
	}
	write(t, dir, "lib/s.go", "edited\n")
	if _, dirty, err := Revision(t.Context(), dir, ""); err != nil || !dirty {
		t.Fatal(dirty, err)
	}
}

// Git can be told not to report what is in a submodule, such as build output.
// Reviews go by that. A comparison doesn't: an agent can set it.
func TestRevisionFollowsWhatToIgnoreInSubmodules(t *testing.T) {
	inModules := func(value string) func(dir string) {
		return func(dir string) {
			run(t, dir, "config", "--file", ".gitmodules", "submodule.lib.ignore", value)
			run(t, dir, "commit", "-qam", "ignore")
		}
	}
	untracked := func(dir string) { write(t, dir, "lib/new", "x\n") }
	edited := func(dir string) { write(t, dir, "lib/s.go", "edited\n") }
	committed := func(dir string) { run(t, dir+"/lib", "commit", "-qm", "x", "--allow-empty") }
	for _, c := range []struct {
		name        string
		set, change func(dir string)
		dirty       bool
	}{
		{"untracked, untracked", inModules("untracked"), untracked, false},
		{"untracked, edited", inModules("untracked"), edited, true},
		{"dirty, edited", inModules("dirty"), edited, false},
		{"dirty, committed", inModules("dirty"), committed, true},
		{"all, committed", inModules("all"), committed, false},
		{"all, staged commit", inModules("all"), func(dir string) { committed(dir); run(t, dir, "add", "-f", "lib") }, true},
		{"for all submodules", func(dir string) { run(t, dir, "config", "diff.ignoreSubmodules", "dirty") }, edited, false},
		{"config comes first", func(dir string) { inModules("all")(dir); run(t, dir, "config", "submodule.lib.ignore", "none") }, untracked, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := repository(t)
			withSubmodule(t, dir)
			c.set(dir)
			c.change(dir)
			status, err := command(t.Context(), dir, Git, "status", "--porcelain")
			if err != nil || (status != "") != c.dirty {
				t.Fatalf("Git itself says %q %v", status, err)
			}
			if _, dirty, err := Revision(t.Context(), dir, ""); err != nil || dirty != c.dirty {
				t.Error(dirty, err)
			}
			// What Mola accepts must be in the commits, whatever Git is told.
			if _, dirty, err := StrictRevision(t.Context(), dir, ""); err != nil || !dirty {
				t.Error(dirty, err)
			}
			if got := changes(t, frozenRules(dir), func() { write(t, dir, "lib/s_test.go", "changed\n") }); got != "frozen lib/s_test.go" {
				t.Error(got)
			}
		})
	}
}
