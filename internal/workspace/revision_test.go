package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRevision(t *testing.T) {
	ctx := t.Context()
	if head, dirty, err := Revision(ctx, t.TempDir(), ""); head != "" || dirty || err != nil {
		t.Fatal("outside Git:", head, dirty, err)
	}
	repo := repository(t)
	state := filepath.Join(repo, ".mola")
	write(t, state, "mola.db", "x")
	head, dirty, err := Revision(ctx, repo, state)
	if len(head) != 40 || dirty || err != nil {
		t.Fatal("only state:", head, dirty, err)
	}
	write(t, repo, "new", "x")
	if again, dirty, err := Revision(ctx, repo, state); again != head || !dirty || err != nil {
		t.Fatal("a new file:", again, dirty, err)
	}
}

func TestCountLines(t *testing.T) {
	repo := repository(t)
	write(t, repo, "gone.go", "1\n2\n3\n")
	run(t, repo, "add", ".")
	run(t, repo, "commit", "-qm", "more")
	if err := os.Remove(filepath.Join(repo, "gone.go")); err != nil {
		t.Fatal(err)
	}
	write(t, repo, "sub/a.go", "1\n2")
	write(t, repo, "top.go", "1\n")
	write(t, repo, "empty", "")
	outside := filepath.Join(t.TempDir(), "secret")
	write(t, filepath.Dir(outside), "secret", "1\n")
	if err := os.Symlink(outside, filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, path string
		lines      int
	}{
		{"a.go", "sub/a.go", 2}, {"./a.go", "sub/a.go", 2}, {"sub/a.go", "sub/a.go", 2}, {filepath.Join(repo, "sub", "a.go"), "sub/a.go", 2},
		{"top.go", "top.go", 1}, {"../top.go", "top.go", 1}, {"gone.go", "gone.go", 3}, {"empty", "empty", 0},
		{"", "", 0}, {"none.go", "", 0}, {"sub", "", 0}, {".", "", 0}, {"link", "", 0}, {outside, "", 0}, {"../../etc/hosts", "", 0}, {"/etc/hosts", "", 0}, {"a.go\nHEAD:top.go", "", 0},
	} {
		path, lines, err := CountLines(t.Context(), filepath.Join(repo, "sub"), c.name)
		if path != c.path || lines != c.lines || (c.path == "") != errors.Is(err, ErrNoFile) {
			t.Errorf("%q: got %q %d %v", c.name, path, lines, err)
		}
	}
	// A project needn't be in Git.
	dir := t.TempDir()
	write(t, dir, "a", "1\n")
	if path, lines, err := CountLines(t.Context(), dir, "a"); path != "a" || lines != 1 || err != nil {
		t.Error(path, lines, err)
	}
	if _, _, err := CountLines(t.Context(), dir, "b"); !errors.Is(err, ErrNoFile) {
		t.Error(err)
	}
}
