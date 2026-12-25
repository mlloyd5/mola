package workspace

import (
	"os"
	"path/filepath"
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

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
