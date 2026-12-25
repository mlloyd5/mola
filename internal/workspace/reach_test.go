package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
		write(t, dir, ".git/hooks/post-index-change", "#!/bin/sh\n"+touch+"\n")
		if err := os.Chmod(filepath.Join(dir, ".git/hooks/post-index-change"), 0o700); err != nil {
			t.Fatal(err)
		}
		// Git writes the index again if a file only looks changed.
		write(t, dir, "s.go", "s\n")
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
			call()
			return Source{Commit: "HEAD", EvaluationFiles: []string{"dep"}}.CheckEvaluator(ctx, w.Root)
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
				// The filter's repository has an edited file.
				want := trap == "fetch" || trap == "filter" && name == "evaluator"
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
	w, err := (&Batch{Backend: Git}).Create(t.Context(), dir, t.TempDir(), "r", "b")
	if err != nil {
		t.Fatal(err)
	}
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
}
