package main

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
)

func TestRouteAllReportsBrokenProjects(t *testing.T) {
	ticketEnv(t)
	root := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"broken", "good"} {
		write(name+"/mola.yaml", "tickets: {prefix: g}\nroutes: [{match: {type: bug}, flow: fix}]")
		write(name+"/flows/fix.yaml", "trigger: {type: ticket}\nlimits: {objective_fields: [issue], max_objective_runs: 1}\nsteps:\n  s: {shell: 'true'}\n")
	}
	write("broken/.mola/tickets.db", strings.Repeat("not a database ", 512))
	id := ok(t, filepath.Join(root, "good"), "", "new", "leak", "-type", "bug", "-label", "approved")
	// Text the store would refuse now: a secret that became known after it
	// was written, or a hand-edited file. route must still neither print the
	// secret nor pass the escape on.
	token := "ghp_" + strings.Repeat("a1B2", 9)
	db, err := sql.Open("sqlite", filepath.Join(root, "good", ".mola", "tickets.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE tickets SET title = ? WHERE id = ?`, "leak "+token+" \x1b[31m", id); err != nil {
		t.Fatal(err)
	}
	db.Close()
	t.Setenv("MOLA_PROJECTS", filepath.Join(root, "projects.yaml"))
	for _, name := range []string{"broken", "good"} {
		if _, err := config.AddProject("", filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	var out strings.Builder
	err = cmdRoute(t.Context(), nil, []string{"-all"}, &out)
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
	if err := os.CopyFS(good, os.DirFS("../../examples/tickets")); err != nil {
		t.Fatal(err)
	}
	// Valid config, but a database that is not SQLite.
	corrupt := t.TempDir()
	if err := os.CopyFS(corrupt, os.DirFS("../../examples/tickets")); err != nil {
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

// Viewing a project that has never run must not need, or create, a database,
// and must show the database once a run creates one.
func TestUIViewsProjectWithoutDatabase(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../examples/tickets")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MOLA_PROJECTS", filepath.Join(t.TempDir(), "projects.yaml"))
	p, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.Settings.StateDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(p.Settings.StateDir, 0o700) })
	if !uiOpens(dir) {
		t.Fatal("a project that has never run should open")
	}
	st, temp, err := openState(p, true)
	if err != nil || !temp {
		t.Fatal("read-only state directory:", temp, err)
	}
	defer st.Close()
	db := filepath.Join(p.Settings.StateDir, "mola.db")
	if _, err := os.Stat(db); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("viewing created a database:", err)
	}
	eng := &engine.Engine{Project: p, Store: st}
	sites, err := openSites(eng, temp)
	if err != nil {
		t.Fatal(err)
	}
	// Live never reads tickets, so only its refresh tick can notice the handoff.
	at := time.Now()
	m := dashboard{ctx: t.Context(), eng: eng, sites: sites, width: 90, height: 24, tab: tabLive, screen: snapshot{at: at}}
	if next, _ := m.Update(refresh{at}); next.(dashboard).eng != eng {
		t.Fatal("switched store before a database existed")
	}

	// A run elsewhere creates the database.
	if err := os.Chmod(p.Settings.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	real, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	real.Close()
	next, _ := m.Update(refresh{at})
	got := next.(dashboard).eng
	if got == eng || got.Project.Dir != p.Dir {
		t.Fatal("dashboard still shows the in-memory store")
	}
	t.Cleanup(func() { got.Store.Close() })
}

// A run may create the database while the dashboard starts. The store chosen
// first must still be known as temporary, or nothing would ever replace it.
func TestUIFollowsDatabaseCreatedDuringStartup(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../examples/tickets")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MOLA_PROJECTS", filepath.Join(t.TempDir(), "projects.yaml"))
	p, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, temp, err := openState(p, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	real, err := store.Open(filepath.Join(p.Settings.StateDir, "mola.db"))
	if err != nil {
		t.Fatal(err)
	}
	real.Close()
	eng := &engine.Engine{Project: p, Store: st}
	sites, err := openSites(eng, temp)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	m := dashboard{ctx: t.Context(), eng: eng, sites: sites, width: 90, height: 24, tab: tabLive, screen: snapshot{at: at}}
	next, _ := m.Update(refresh{at})
	got := next.(dashboard).eng
	if got == eng {
		t.Fatal("dashboard kept the in-memory store")
	}
	t.Cleanup(func() { got.Store.Close() })
}
