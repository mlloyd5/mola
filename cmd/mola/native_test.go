package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/proc"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// TestMain lets a flow step run this test binary as mola: the engine gives
// steps their own executable as $MOLA_BIN.
func TestMain(m *testing.M) {
	if os.Getenv("MOLA_TEST_MAIN") == "1" {
		main()
		os.Exit(0)
	}
	// These tests create repositories. Started by git rebase --exec or a hook,
	// they would otherwise change the repository Git was working on.
	proc.ClearGitRepo()
	// Whoever runs them may sign each commit, or have hooks for all repositories.
	os.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	os.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	// Nor may they read the settings of whoever runs them.
	empty, err := os.CreateTemp("", "mola-settings-*.yaml")
	if err != nil {
		panic(err)
	}
	empty.Close()
	os.Setenv("MOLA_SETTINGS", empty.Name())
	code := m.Run()
	os.Remove(empty.Name())
	os.Exit(code)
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
	b := loadBoard(t.Context(), sites)
	if w, ok := b.sites[sites[0]]; !ok || w.err != nil || len(w.rows) != 0 {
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

	// Hold takes the approval off at a new revision; the ticket is then closed
	// so the flow below sees only the bug.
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
	if i < 0 || !strings.Contains(strings.Join(c.m.screen.rows[c.m.pos].actions[i].list, "\n"), filed[0].ID+"  Follow-up") {
		t.Fatalf("no close-filed action listing %s: %+v", filed[0].ID, c.m.screen.rows[c.m.pos].actions)
	}
	// Completing or releasing first would leave the follow-up behind the CLI.
	for _, a := range c.m.screen.rows[c.m.pos].actions {
		if (a.key == "c" || a.key == "r") && !strings.Contains(a.ask, "1 filed ticket stays open") {
			t.Fatalf("%s does not say the follow-up stays open: %s", a.key, a.ask)
		}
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
	if a := c.m.screen.rows[c.m.pos].actions[1]; a.key != "r" || !strings.Contains(a.ask, "1 filed ticket stays open") {
		t.Fatalf("the ticket filed later is not counted: %+v", a)
	}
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

// A run that filed more tickets than fit in a question: f lists them all as
// text, one per line with its title, and y waits until each has been on
// screen. Before, the IDs were in the question, cut off at the screen's edge,
// and y closed tickets the operator never saw.
func TestCloseFiledListsEveryTicket(t *testing.T) {
	dir := nativeProject(t)
	bug := ok(t, dir, "", "new", "Crash on empty input", "-type", "bug")
	ok(t, dir, "", "label", bug, "approved")
	if _, err := mola(t, "", "-C", dir, "poll", "fix"); err != nil {
		t.Fatal(err)
	}
	owner := strings.TrimPrefix(show(t, dir, bug).Assignee, "mola:")
	p, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ticketdb.Open(ticketdb.Path(p), ticketdb.OptionsFor(p))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 29 {
		if _, err := s.Create(t.Context(), ticketdb.Actor{Run: owner}, ticketdb.New{Title: fmt.Sprintf("Follow-up %d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	filed := decode[[]jsonTicket](t, ok(t, dir, "", "list", "-json", "-type", "task"))
	if len(filed) != 30 {
		t.Fatalf("filed %d", len(filed))
	}

	c := nativeConsole(t, dir)
	c.m.width = 60
	c.refresh()
	c.choose(bug)
	if c.press("f") != nil || c.m.confirm == nil {
		t.Fatal("f did not ask:", c.text())
	}
	seen := c.text()
	if c.press("y") != nil || c.m.confirm == nil {
		t.Fatal("y ran before the list was read to the end")
	}
	for !c.m.textEnd() {
		c.press("j")
		seen += c.text()
	}
	if !strings.Contains(seen, "Close the 30 tickets listed above?") {
		t.Fatal("question:", c.text())
	}
	for _, f := range filed {
		if !strings.Contains(seen, f.ID+"  "+f.Title) {
			t.Fatalf("%s was never on screen:\n%s", f.ID, seen)
		}
	}
	cmd := c.press("y")
	if cmd == nil {
		t.Fatal("y did not run at the end of the list")
	}
	c.update(cmd())
	if got := decode[[]jsonTicket](t, ok(t, dir, "", "list", "-json", "-type", "task")); len(got) != 0 {
		t.Fatalf("left open: %v (%s)", ids(got), c.m.message)
	}
}

func TestTicketHelpOutsideProject(t *testing.T) {
	ticketEnv(t)
	out, err := mola(t, "", "-C", t.TempDir(), "ticket", "help")
	if err != nil || !strings.Contains(out, "usage: mola ticket") {
		t.Fatal(out, err)
	}
}

// A project with .beads/ and no tickets.db may still have its tickets in
// Beads: validate, route and every mola ticket command but import refuse
// it, and say how to move, so a first new can't start a second backlog. tickets.source: beads
// no longer loads.
func TestTicketRefusedWithTicketsLeftInBeads(t *testing.T) {
	ticketEnv(t)
	dir := ticketProject(t, "routes: [{match: {}, flow: fix}]\n")
	if err := os.Mkdir(filepath.Join(dir, "flows"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "flows", "fix.yaml"), []byte(nativeFlow), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, ".beads"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"ticket", "new", "x"}, {"ticket", "list"}, {"ticket", "claim"}, {"ticket", "close", "t-1"}, {"ticket", "export"}, {"route"}, {"validate"}} {
		if _, err := mola(t, "", append([]string{"-C", dir}, args...)...); err == nil || !strings.Contains(err.Error(), "found Beads tickets in "+filepath.Join(dir, ".beads")) || !strings.Contains(err.Error(), "mola ticket import -from-beads") {
			t.Fatal(args, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".mola")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	// Saying native starts without them.
	if err := os.WriteFile(filepath.Join(dir, "mola.yaml"), []byte("tickets: {source: native}\nroutes: [{match: {}, flow: fix}]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ok(t, dir, "", "list")

	// A project that reads no tickets has nothing to move: validate accepts
	// it, as serve does. mola ticket still refuses it.
	cron := ticketProject(t, "")
	if err := os.Mkdir(filepath.Join(cron, "flows"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cron, "flows", "tidy.yaml"), []byte("trigger: {type: cron, schedule: '@daily'}\nsteps:\n  s: {shell: 'true'}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(cron, ".beads"), 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := mola(t, "", "-C", cron, "validate"); err != nil || !strings.Contains(out, "1 flow") {
		t.Fatal(out, err)
	}
	fails(t, cron, "found Beads tickets", "new", "x")

	beads := ticketProject(t, "tickets: {source: beads}\n")
	for _, args := range [][]string{{"ticket", "list"}, {"ticket", "import", "-from-beads"}, {"route"}} {
		if _, err := mola(t, "", append([]string{"-C", beads}, args...)...); err == nil || !strings.Contains(err.Error(), "tickets.source: beads is no longer supported") {
			t.Fatal(args, err)
		}
	}
}

// workConsole is the console on its Work screen, with web's store.
func workConsole(t *testing.T) (*console, *ticketdb.Store) {
	t.Helper()
	c := newConsole(t)
	c.m.tab = tabWork
	return c, c.store("web")
}

// runCmd executes cmd and returns its messages, a batch's in order.
func runCmd(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if b, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, c := range b {
			out = append(out, runCmd(c)...)
		}
		return out
	}
	return []tea.Msg{msg}
}

// boards keeps the ticket readings among msgs.
func boards(msgs []tea.Msg) []*board {
	var out []*board
	for _, m := range msgs {
		if b, ok := m.(*board); ok {
			out = append(out, b)
		}
	}
	return out
}

// The dashboard reads tickets on each tick: a ticket created between ticks
// appears without g, and the header gives when the rows were read.
func TestDashboardRefreshReadsTickets(t *testing.T) {
	c, s := workConsole(t)
	c.refresh()
	w, err := s.Create(t.Context(), ticketdb.Operator, ticketdb.New{Title: "Made between ticks", Type: "bug"})
	c.check(err)
	cmd := c.update(refresh{})
	if cmd == nil {
		t.Fatal("a tick did not read tickets")
	}
	for _, b := range boards(runCmd(cmd)) {
		c.update(b)
	}
	if got := c.text(); !strings.Contains(got, "tickets read "+c.m.board.oldest().Local().Format(time.TimeOnly)) {
		t.Fatal("header:", got)
	}
	c.m.loading = false
	c.update(c.m.read()())
	if got := c.text(); !strings.Contains(got, w.ID) {
		t.Fatal("the new ticket did not appear:", got)
	}
}

// Readings that overlap merge per project by when each was read, so a
// decision's result is never replaced by an older reading that arrives
// later: two approvals in a row, the second's reading delivered first.
func TestDecisionReadingSurvivesOverlap(t *testing.T) {
	c, s := workConsole(t)
	var ids []string
	for _, title := range []string{"one", "two"} {
		w, err := s.Create(t.Context(), ticketdb.Operator, ticketdb.New{Title: title, Type: "bug"})
		c.check(err)
		ids = append(ids, w.ID)
	}
	c.refresh()
	approve := func(id string) []*board {
		c.choose(id)
		if c.press("a") != nil || c.m.confirm == nil {
			t.Fatal("no approve for", id, c.text())
		}
		msgs := runCmd(c.press("y"))
		return boards(runCmd(c.update(msgs[0])))
	}
	first := approve(ids[0])
	second := approve(ids[1])
	if len(first) != 1 || len(second) != 1 {
		t.Fatal("a decision did not read tickets at once:", len(first), len(second))
	}
	c.update(second[0])
	c.update(first[0])
	c.m.loading = false
	c.update(c.m.read()())
	got := c.text()
	for _, id := range ids {
		i := slices.IndexFunc(c.m.screen.rows, func(e entry) bool { return strings.Contains(e.label, id) })
		if i < 0 || !strings.HasPrefix(strings.TrimSpace(c.m.screen.rows[i].label), "routed") {
			t.Fatalf("the reading after approving %s was dropped:\n%s", id, got)
		}
	}
	if c.m.reading != 0 {
		t.Fatal("readings under way:", c.m.reading)
	}
}

// Deferring without a date sets the status deferred; the Work screen lists
// it as waiting.
func TestWorkListsDeferred(t *testing.T) {
	c, s := workConsole(t)
	w, err := s.Create(t.Context(), ticketdb.Operator, ticketdb.New{Title: "Later", Type: "bug"})
	c.check(err)
	if _, err := s.Defer(t.Context(), ticketdb.Operator, w.ID, ticket.Guard{}, ""); err != nil {
		t.Fatal(err)
	}
	c.refresh()
	c.choose(w.ID)
	if r := c.m.screen.rows[c.m.pos]; !strings.HasPrefix(strings.TrimSpace(r.label), "waiting") || !strings.Contains(r.detail, "status is deferred") {
		t.Fatalf("%+v", r)
	}
}

// Imported tickets that a finished run still holds: import lists the open
// and deferred ones, and the dashboard says that releasing them doesn't make
// them run: one stays deferred, and an imported approval names no flow.
func TestImportedClaimsOnDashboard(t *testing.T) {
	dir := nativeProject(t)
	rec := func(id, status, assignee string) string {
		return fmt.Sprintf(`{"id":%q,"title":"T","description":"","acceptance":"","type":"bug","priority":2,"status":%q,"assignee":%q,"revision":"1",`+
			`"created_by":"operator","created_at":"2026-12-01T00:00:00Z","updated_at":"2026-12-01T00:00:00Z","labels":["approved"],"links":[],`+
			`"events":[{"revision":"1","at":"2026-12-01T00:00:00Z","actor":"operator","kind":"create","data":{}}]}`, id, status, assignee)
	}
	in := strings.Join([]string{rec("mo-aaaa", "deferred", "mola:run-7"), rec("mo-bbbb", "open", "mola:run-8"), rec("mo-cccc", "in_progress", "mola:run-9")}, "\n")
	if out := ok(t, dir, in, "import", "-"); !strings.HasSuffix(out, "mola ticket reopen <id> from a deferred one: mo-aaaa mo-bbbb") {
		t.Fatal(out)
	}
	c := nativeConsole(t, dir)
	for _, r := range []string{"run-7", "run-8"} {
		c.finish(c.m.eng.Store, r, "x@1", `{}`, store.StatusSucceeded, "")
	}
	c.m.tab = tabWork
	for id, want := range map[string]string{"mo-aaaa": "It stays deferred until you reopen it.", "mo-bbbb": "It needs your approval before it runs again."} {
		c.refresh()
		c.choose(id)
		i := slices.IndexFunc(c.m.screen.rows[c.m.pos].actions, func(a action) bool { return a.key == "r" })
		if i < 0 || c.m.screen.rows[c.m.pos].actions[i].ask != "Release "+id+"? "+want {
			t.Fatalf("%s: %+v", id, c.m.screen.rows[c.m.pos].actions)
		}
	}
	c.refresh()
	c.choose("mo-aaaa")
	c.decide("r")
	if got := show(t, dir, "mo-aaaa"); got.Status != "deferred" || got.Assignee != "" {
		t.Fatalf("%+v %s", got, c.m.message)
	}
}
