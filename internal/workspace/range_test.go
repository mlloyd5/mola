package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommitted(t *testing.T) {
	ctx, repo := t.Context(), repository(t)
	head := func() string {
		t.Helper()
		h, err := Head(ctx, repo)
		if err != nil || h == "" {
			t.Fatal(h, err)
		}
		return h
	}
	commit := func() {
		t.Helper()
		run(t, repo, "add", "-A", ".")
		run(t, repo, "commit", "-qm", "x")
	}
	write(t, repo, "tools/rules/x.md", "x")
	write(t, repo, "app/mola.yaml", "x")
	write(t, repo, "app/ci/a", "x")
	if err := os.Symlink(filepath.Join("..", "tools", "rules"), filepath.Join(repo, "app", ".claude")); err != nil {
		t.Fatal(err)
	}
	commit()
	r := Rules{Project: filepath.Join(repo, "app"), Workdir: filepath.Join(repo, "app"), Control: []string{"mola.yaml", "flows"}, Protect: []string{"ci"}}
	from := head()
	for _, c := range []struct{ path, want string }{
		{"app/main.go", ""},
		{"ci/a", ""}, // protect is about the workdir
		{"mola.yaml", ""},
		{"app/ci/deep/b", "protected app/ci/deep/b"},
		{"app/mola.yaml", "control app/mola.yaml"},
		{"app/flows/new.yaml", "control app/flows/new.yaml"},
		{".codex/config.toml", "control .codex/config.toml"},
		{"tools/rules/x.md", "control tools/rules/x.md"}, // behind the link
		{".lfsconfig", "control .lfsconfig"},
	} {
		write(t, repo, c.path, "changed")
		commit()
		changes, err := r.Committed(ctx, from, "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, ch := range changes {
			got += ch.Kind + " " + ch.Path
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.path, got, c.want)
		}
		from = head()
	}
	// Changed back is as if nothing had happened.
	write(t, repo, "app/mola.yaml", "again")
	commit()
	write(t, repo, "app/mola.yaml", "changed")
	commit()
	if changes, err := r.Committed(ctx, from, "HEAD"); err != nil || len(changes) != 0 {
		t.Error(changes, err)
	}
	if diff, err := DiffBetween(ctx, filepath.Join(repo, "app"), from+"~1", from); err != nil || !strings.Contains(diff, "b/.lfsconfig") {
		t.Error("the diff is about the whole checkout:", diff, err)
	}
}
