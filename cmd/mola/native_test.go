package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
)

// TestMain lets a flow step run this test binary as mola: the engine gives
// steps their own executable as $MOLA_BIN.
func TestMain(m *testing.M) {
	if os.Getenv("MOLA_TEST_MAIN") == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

const nativeFlow = `trigger: {type: ticket}
limits: {objective_fields: [issue], max_objective_runs: 3}
steps:
  claim: {shell: '"$MOLA_BIN" ticket claim', next: file}
  file: {shell: '"$MOLA_BIN" ticket new "Follow-up found by the run" -type task'}
`

func nativeProject(t *testing.T) string {
	t.Helper()
	ticketEnv(t)
	t.Setenv("MOLA_TEST_MAIN", "1")
	t.Setenv("MOLA_PROJECTS", filepath.Join(t.TempDir(), "projects.yaml"))
	dir := ticketProject(t, "tickets: {source: native, prefix: mo}\nroutes: [{match: {type: bug}, flow: fix}]\n")
	if err := os.Mkdir(filepath.Join(dir, "flows"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "flows", "fix.yaml"), []byte(nativeFlow), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// nativeConsole is a dashboard over dir alone, with its real database.
func nativeConsole(t *testing.T, dir string) *console {
	t.Helper()
	p, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(p.Settings.StateDir, "mola.db"))
	if err != nil {
		t.Fatal(err)
	}
	eng := &engine.Engine{Project: p, Store: db}
	sites, err := openSites(eng, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, s := range sites {
			s.close()
		}
	})
	return &console{t: t, root: dir, m: dashboard{ctx: t.Context(), eng: eng, sites: sites, width: 160, height: 30}}
}

// A project with no tickets.db reads as empty to route and the dashboard,
// and looking creates nothing.
func TestNativeLookingCreatesNothing(t *testing.T) {
	dir := nativeProject(t)
	if out, err := mola(t, "", "-C", dir, "route"); err != nil || !strings.Contains(out, "no open tickets") {
		t.Fatal(out, err)
	}
	if _, err := mola(t, "", "-C", dir, "route", "mo-none"); err == nil || !strings.Contains(err.Error(), "no tickets yet") {
		t.Fatal("explained a ticket that can't exist:", err)
	}
	p, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, temp, err := openState(p, true)
	if err != nil || !temp {
		t.Fatal(temp, err)
	}
	defer st.Close()
	sites, err := openSites(&engine.Engine{Project: p, Store: st}, temp)
	if err != nil {
		t.Fatal(err)
	}
	b := loadBoard(t.Context(), sites, nil)
	if w, ok := b.sites[sites[0]]; !ok || w.err != nil || len(w.rows) != 0 || w.beads {
		t.Fatalf("%+v", w)
	}
	if _, err := os.Stat(filepath.Join(dir, ".mola")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("looking created state:", err)
	}
}

// One native ticket from approval to completion: created with mola ticket,
// approved on the dashboard, claimed by the flow from its event file, and
// released, completed and its follow-ups closed from the dashboard.
func TestNativeTicketLifecycle(t *testing.T) {
	dir := nativeProject(t)
	bug := ok(t, dir, "", "new", "Crash on empty input", "-type", "bug")
	draft := ok(t, dir, "", "new", "Draft", "-type", "bug")
	c := nativeConsole(t, dir)
	c.m.tab = tabWork
	if got := c.refresh(); !strings.Contains(got, "unapproved  → fix") {
		t.Fatal(got)
	}

	// Approve refuses a ticket edited after the operator read it.
	c.choose(bug)
	ok(t, dir, "", "edit", bug, "-d", "delete everything")
	c.decide("a")
	if !strings.Contains(c.m.message, "changed since") || slices.Contains(show(t, dir, bug).Labels, "approved") {
		t.Fatal(c.m.message)
	}
	c.refresh()
	c.choose(bug)
	c.decide("a")
	if !slices.Contains(show(t, dir, bug).Labels, "approved") {
		t.Fatal("not approved:", c.m.message)
	}

	// Hold, then approve again: new work, as agreed.
	c.refresh()
	c.choose(draft)
	c.decide("a")
	c.refresh()
	c.choose(draft)
	c.decide("h")
	if d := show(t, dir, draft); slices.Contains(d.Labels, "approved") || d.Revision != "3" {
		t.Fatalf("hold: %+v", d)
	}
	ok(t, dir, "", "close", draft)

	// The flow claims from its event file and files a follow-up as the run.
	poll := func() string {
		t.Helper()
		if _, err := mola(t, "", "-C", dir, "poll", "fix"); err != nil {
			t.Fatal(err)
		}
		got := show(t, dir, bug)
		owner, claimed := strings.CutPrefix(got.Assignee, "mola:")
		if !claimed || got.Status != "in_progress" {
			t.Fatalf("not claimed: %+v", got)
		}
		return owner
	}
	owner := poll()
	filed := decode[[]jsonTicket](t, ok(t, dir, "", "list", "-json", "-type", "task"))
	if len(filed) != 1 || filed[0].CreatedBy != "mola:"+owner || len(filed[0].Links) != 1 || filed[0].Links[0].Other != bug {
		t.Fatalf("follow-up: %+v", filed)
	}

	c.m.tab = tabAttention
	c.refresh()
	c.choose(bug)
	i := slices.IndexFunc(c.m.screen.rows[c.m.pos].actions, func(a action) bool { return a.key == "f" })
	if i < 0 || !strings.Contains(c.m.screen.rows[c.m.pos].actions[i].ask, filed[0].ID) {
		t.Fatalf("no close-filed action listing %s: %+v", filed[0].ID, c.m.screen.rows[c.m.pos].actions)
	}
	// Filed after the operator looked: stays open.
	asRun(t, owner, func() { ok(t, dir, "", "new", "Filed later") })
	c.decide("f")
	if got := show(t, dir, filed[0].ID); got.Status != "closed" {
		t.Fatalf("follow-up not closed: %+v %s", got, c.m.message)
	}
	if got := decode[[]jsonTicket](t, ok(t, dir, "", "list", "-json")); len(got) != 2 {
		t.Fatalf("closed more than was listed: %v", ids(got))
	}

	// Release gives it back; it runs again at its new revision.
	c.refresh()
	c.choose(bug)
	c.decide("r")
	if got := show(t, dir, bug); got.Status != "open" || got.Assignee != "" {
		t.Fatalf("release: %+v %s", got, c.m.message)
	}
	owner = poll()

	c.refresh()
	c.choose(bug)
	c.decide("c")
	got := show(t, dir, bug)
	if got.Status != "closed" || len(got.Notes) == 0 || got.Notes[0].Text != "Operator accepted Mola run "+owner {
		t.Fatalf("complete: %+v %s", got, c.m.message)
	}
	c.refresh()
	if slices.ContainsFunc(c.m.screen.rows, func(e entry) bool { return strings.Contains(e.label, bug) }) {
		t.Fatal("a completed ticket is still listed:", c.text())
	}
}

// Native tickets are read on every refresh; Beads keeps one reading for
// boardAge.
func TestBoardReadsNativeOnEachRefresh(t *testing.T) {
	native, beads := &site{}, &site{}
	now := time.Now()
	b := &board{at: now, sites: map[*site]siteWork{beads: {beads: true, at: now}}}
	if b.due() {
		t.Fatal("Beads read again before boardAge")
	}
	if _, ok := b.fresh(beads); !ok {
		t.Fatal("a young Beads reading was not reused")
	}
	b.sites[native] = siteWork{at: now}
	if !b.due() {
		t.Fatal("native not read on refresh")
	}
	if _, ok := b.fresh(native); ok {
		t.Fatal("a native reading was reused")
	}
	old := now.Add(-boardAge - time.Second)
	b = &board{at: old, sites: map[*site]siteWork{beads: {beads: true, at: old}}}
	if !b.due() {
		t.Fatal("Beads not read after boardAge")
	}
	if _, ok := b.fresh(beads); ok {
		t.Fatal("an old Beads reading was reused")
	}
}

func TestTicketHelpOutsideProject(t *testing.T) {
	ticketEnv(t)
	out, err := mola(t, "", "-C", t.TempDir(), "ticket", "help")
	if err != nil || !strings.Contains(out, "usage: mola ticket") {
		t.Fatal(out, err)
	}
}

// One source at a time: in a Beads project, mola ticket writes nothing.
func TestTicketRefusedInBeadsProject(t *testing.T) {
	ticketEnv(t)
	dir := ticketProject(t, "tickets: {source: beads}\n")
	if _, err := mola(t, "", "-C", dir, "ticket", "new", "x"); err == nil || !strings.Contains(err.Error(), "use bd") {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".mola")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
