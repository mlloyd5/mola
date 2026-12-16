package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
)

func TestRouteAllReportsBrokenProjects(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("bin/bd", "#!/bin/sh\ncat issues.json\n")
	for _, name := range []string{"broken", "good"} {
		write(name+"/mola.yaml", "routes: [{match: {type: bug}, flow: fix}]")
		write(name+"/flows/fix.yaml", "trigger: {type: ticket}\nlimits: {objective_fields: [issue], max_objective_runs: 1}\nsteps:\n  s: {shell: 'true'}\n")
	}
	token := "ghp_" + strings.Repeat("a1B2", 9)
	write("good/issues.json", `[{"id":"g-1","title":"leak `+token+` \u001b[31m","issue_type":"bug","status":"open","revision":"1","labels":["approved"]}]`)
	t.Setenv("PATH", filepath.Join(root, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("MOLA_PROJECTS", filepath.Join(root, "projects.yaml"))
	for _, name := range []string{"broken", "good"} {
		if _, err := config.AddProject("", filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	var out strings.Builder
	err := cmdRoute(t.Context(), nil, []string{"-all"}, &out)
	if err == nil || !strings.Contains(err.Error(), "broken") || strings.Contains(err.Error(), "good") {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "→ fix") || strings.Contains(got, token) || strings.Contains(got, "\x1b") {
		t.Fatal(got)
	}
}

// One broken project must not stop the dashboard opening the others.
func TestUIOpensFirstProjectThatLoads(t *testing.T) {
	broken, good := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(broken, "mola.yaml"), []byte("routes: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(good, os.DirFS("../../examples/beads")); err != nil {
		t.Fatal(err)
	}
	// Valid config, but a database that is not SQLite.
	corrupt := t.TempDir()
	if err := os.CopyFS(corrupt, os.DirFS("../../examples/beads")); err != nil {
		t.Fatal(err)
	}
	p, err := config.Load(corrupt)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.Settings.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.Settings.StateDir, "mola.db"), []byte(strings.Repeat("not a database ", 512)), 0o600); err != nil {
		t.Fatal(err)
	}
	refs := []config.ProjectRef{{Name: "broken", Dir: broken}, {Name: "corrupt", Dir: corrupt}, {Name: "good", Dir: good}}
	if got := uiProject(refs, "."); got != good {
		t.Fatal("opened", got)
	}
	if _, err := os.Stat(filepath.Join(good, ".mola", "mola.db")); err == nil {
		t.Fatal("choosing a project created its database")
	}
	if got := uiProject(refs[:1], "."); got != broken {
		t.Fatal("with nothing loadable, want the first so its error shows; got", got)
	}
}
