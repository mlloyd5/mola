package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/store"
)

// console drives a dashboard over stub projects, one key at a time.
type console struct {
	t    *testing.T
	root string
	m    dashboard
}

func newConsole(t *testing.T) *console {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	c := &console{t: t, root: t.TempDir()}
	// The stub logs writes and serves reads from issues.json.
	c.write("bin/bd", `#!/bin/sh
case "$1" in
  list|ready) cat issues.json;;
  show) jq --arg id "$3" 'map(select(.id==$id))' issues.json;;
  *) printf '%s|' "$@" >> writes; echo >> writes;;
esac
`)
	for _, name := range []string{"api", "web"} {
		c.write(name+"/mola.yaml", "routes: [{match: {type: [bug, task]}, flow: fix}]")
		c.write(name+"/flows/fix.yaml", "trigger: {type: ticket}\nlimits: {objective_fields: [issue], max_objective_runs: 5}\nsteps:\n  s: {shell: 'true'}\n")
		c.write(name+"/issues.json", "[]")
	}
	t.Setenv("PATH", filepath.Join(c.root, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("MOLA_PROJECTS", filepath.Join(c.root, "projects.yaml"))
	for _, name := range []string{"api", "web"} {
		_, err := config.AddProject("", filepath.Join(c.root, name))
		c.check(err)
	}
	p, err := config.Load(filepath.Join(c.root, "api"))
	c.check(err)
	db, err := store.Open(filepath.Join(p.Settings.StateDir, "mola.db"))
	c.check(err)
	eng := &engine.Engine{Project: p, Store: db}
	sites, err := openSites(eng, false)
	c.check(err)
	t.Cleanup(func() {
		for _, s := range sites {
			s.close()
		}
	})
	c.m = dashboard{ctx: t.Context(), eng: eng, sites: sites, width: 110, height: 24}
	return c
}

func (c *console) check(err error) {
	c.t.Helper()
	if err != nil {
		c.t.Fatal(err)
	}
}

func (c *console) write(name, body string) {
	c.t.Helper()
	path := filepath.Join(c.root, name)
	c.check(os.MkdirAll(filepath.Dir(path), 0o700))
	c.check(os.WriteFile(path, []byte(body), 0o700))
}

func (c *console) writes(project string) string {
	b, err := os.ReadFile(filepath.Join(c.root, project, "writes"))
	if !os.IsNotExist(err) {
		c.check(err)
	}
	return string(b)
}

func (c *console) update(msg tea.Msg) tea.Cmd {
	next, cmd := c.m.Update(msg)
	c.m = next.(dashboard)
	return cmd
}

func (c *console) refresh() string {
	c.t.Helper()
	c.update(loadBoard(c.t.Context(), c.m.sites))
	c.m.loading = false
	c.update(c.m.read()())
	return c.text()
}

func (c *console) text() string { return ansi.Strip(c.m.View().Content) }

func (c *console) press(key string) tea.Cmd {
	msg := tea.KeyPressMsg{Code: []rune(key)[0], Text: key}
	if key == "enter" {
		msg = tea.KeyPressMsg{Code: tea.KeyEnter}
	} else if key == "esc" {
		msg = tea.KeyPressMsg{Code: tea.KeyEscape}
	}
	return c.update(msg)
}

// decide presses key, confirms it, and applies the result.
func (c *console) decide(key string) {
	c.t.Helper()
	if c.press(key) != nil || c.m.confirm == nil {
		c.t.Fatalf("%s did not ask for confirmation:\n%s", key, c.text())
	}
	cmd := c.press("y")
	if cmd == nil || !c.m.busy {
		c.t.Fatalf("%s did not run", key)
	}
	c.update(cmd())
}

func (c *console) choose(label string) {
	c.t.Helper()
	i := slices.IndexFunc(c.m.screen.rows, func(e entry) bool { return strings.Contains(e.label, label) })
	if i < 0 {
		c.t.Fatalf("no row %q in:\n%s", label, c.text())
	}
	c.m.selectRow(i)
}

func (c *console) finish(db *store.Store, id, eventID, data, status, msg string) {
	c.t.Helper()
	fin := time.Now()
	r := &store.Run{ID: id, Flow: "fix", EventID: eventID, Event: data, Status: store.StatusRunning, StartedAt: fin.Add(-time.Minute)}
	c.check(db.CreateRun(c.t.Context(), r))
	r.Status, r.Error, r.FinishedAt = status, msg, &fin
	c.check(db.FinishRun(c.t.Context(), r))
}

func tickets(t *testing.T, v ...map[string]any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAttention(t *testing.T) {
	c := newConsole(t)
	ctx := t.Context()
	db := c.m.eng.Store
	if got := c.refresh(); !strings.Contains(got, "Nothing needs you.") {
		t.Fatal(got)
	}
	if _, err := os.Stat(filepath.Join(c.root, "web", ".mola")); !os.IsNotExist(err) {
		t.Fatal("looking at a project created state in it", err)
	}

	c.finish(db, "bad-run", "manual:1", "{}", store.StatusFailed, "tests broke")
	c.finish(db, "ticket-run", "a-1@1", `{"issue":"a-1"}`, store.StatusSucceeded, "")
	c.finish(db, "lost-run", "a-2@1", `{"issue":"a-2"}`, store.StatusFailed, "boom")
	// A worker that stopped without reporting back.
	c.check(db.Enqueue(ctx, "fix", "", "", []event.Event{{ID: "stuck"}}))
	claim, err := db.Claim(ctx, "fix")
	c.check(err)
	run := &store.Run{ID: "stuck-run", Flow: "fix", EventID: "stuck", Event: "{}", Status: store.StatusRunning, StartedAt: time.Now()}
	c.check(db.StartRun(ctx, run, claim.Token))
	fin := time.Now()
	run.Status, run.Error, run.FinishedAt = store.StatusFailed, "timed out", &fin
	c.check(db.Finalize(ctx, run, nil, true))

	c.write("api/issues.json", tickets(t,
		map[string]any{"id": "a-1", "title": "Done one", "issue_type": "bug", "status": "in_progress", "assignee": "mola:ticket-run", "revision": "7"},
		map[string]any{"id": "a-2", "title": "Failed one", "issue_type": "bug", "status": "in_progress", "assignee": "mola:lost-run"},
	))
	c.write("web/issues.json", tickets(t,
		map[string]any{"id": "w-1", "title": "Odd type", "issue_type": "chore", "status": "open", "labels": []string{"approved"}},
		map[string]any{"id": "w-2", "title": "Draft", "issue_type": "task", "status": "open"},
		map[string]any{"id": "w-3", "title": "Unapproved and unrouted", "issue_type": "chore", "status": "open"},
	))
	c.refresh()
	var kinds []string
	for _, r := range c.m.screen.rows {
		kinds = append(kinds, strings.Fields(r.label)[0])
	}
	// The run behind a-2 appears once, as the ticket.
	if want := []string{"interrupted", "failed", "failed", "review", "unrouted", "approval"}; !slices.Equal(kinds, want) {
		t.Fatalf("got %v, want %v\n%s", kinds, want, c.text())
	}

	// Declining does nothing; accepting acts on the right project.
	c.choose("manual:1")
	c.press("x")
	if c.press("n") != nil || c.m.confirm != nil {
		t.Fatal("declining still acted")
	}
	c.decide("x")
	if got := c.refresh(); strings.Contains(got, "manual:1") {
		t.Fatal("dismissed run still listed", got)
	}
	c.choose("stuck")
	c.decide("r")
	if d, err := db.Delivery(ctx, "fix", "stuck"); err != nil || d.State != "queued" {
		t.Fatal(d, err)
	}
	c.refresh()
	c.choose("a-1")
	c.decide("c")
	c.choose("a-2")
	c.decide("r")
	writes := c.writes("api")
	for _, want := range []string{
		"update|a-1|--if-revision|7|--if-assignee|mola:ticket-run|--if-status|in_progress|--status|closed|",
		"update|a-2|--if-assignee|mola:lost-run|--if-status|in_progress|--status|open|--assignee||",
	} {
		if !strings.Contains(writes, want) {
			t.Fatalf("missing %q in %q", want, writes)
		}
	}
	if c.writes("web") != "" {
		t.Fatal("changed another project")
	}

	// A run opens in its own project, and esc returns to the same row.
	c.refresh()
	c.choose("a-1")
	c.press("t")
	if c.m.run != "ticket-run" {
		t.Fatal("timeline not opened", c.m.run)
	}
	key := c.m.back
	c.press("esc")
	c.refresh()
	if c.m.run != "" || c.m.selected != key {
		t.Fatal("did not return to the row", c.m.selected)
	}
	c.choose("to approve")
	c.press("enter")
	if c.m.tab != tabWork {
		t.Fatal("approval row should open Work")
	}
}

func TestWorkApprovesWhatWasRead(t *testing.T) {
	c := newConsole(t)
	draft := map[string]any{"id": "w-1", "title": "Draft", "issue_type": "task", "status": "open", "revision": "1", "updated_at": "day 1",
		"description": "line one\nhostile \x1b[2J line", "acceptance_criteria": "it works"}
	c.write("web/issues.json", tickets(t, draft))
	c.m.tab = tabWork
	if got := c.refresh(); !strings.Contains(got, "unapproved  → fix") {
		t.Fatal(got)
	}
	c.choose("w-1")
	c.press("enter")
	if got := c.m.View().Content; !strings.Contains(got, "line one") || !strings.Contains(got, "it works") || strings.Contains(got, "\x1b[2J") {
		t.Fatal(got)
	}
	c.press("esc")

	// Edited after the operator read it.
	draft["description"], draft["updated_at"] = "delete everything", "day 2"
	c.write("web/issues.json", tickets(t, draft))
	c.decide("a")
	if !strings.Contains(c.m.message, "changed since you read it") || c.writes("web") != "" {
		t.Fatal(c.m.message, c.writes("web"))
	}
	c.refresh()
	c.decide("a")
	if got := c.writes("web"); got != "label|add|w-1|approved|\n" {
		t.Fatal(got, c.m.message)
	}
	draft["labels"] = []string{"approved"}
	c.write("web/issues.json", tickets(t, draft))
	if got := c.refresh(); !strings.Contains(got, "routed      → fix") {
		t.Fatal(got)
	}
	c.decide("h")
	if got := c.writes("web"); !strings.HasSuffix(got, "label|remove|w-1|approved|\n") {
		t.Fatal(got)
	}
}

func TestBrokenProjectAndSwitching(t *testing.T) {
	c := newConsole(t)
	c.refresh()
	c.m.tab = tabRuns
	c.press("o")
	if c.m.project() != "web" {
		t.Fatal("did not switch", c.m.project())
	}
	c.press("o")
	if c.m.project() != "api" {
		t.Fatal("did not wrap around", c.m.project())
	}

	c2 := newConsole(t)
	c2.write("web/mola.yaml", "nonsense: true")
	got := c2.refresh()
	if !strings.Contains(got, "broken") || !strings.Contains(got, "web") {
		t.Fatal(got)
	}
	c2.write("web/mola.yaml", "agents: {}")
	c2.check(os.Remove(filepath.Join(c2.root, "web/flows/fix.yaml")))
	if got := c2.refresh(); !strings.Contains(got, "Nothing needs you.") {
		t.Fatal("did not recover", got)
	}
}

func TestConfirmationFitsNarrowTerminal(t *testing.T) {
	c := newConsole(t)
	c.m.width, c.m.height = 60, 14
	long := "Worker stopped and effects checked? Run #123 again from the start?"
	c.m.screen = snapshot{rows: []entry{{key: "x", label: "x", actions: []action{{key: "r", ask: long}}}}}
	c.press("r")
	got := strings.Join(strings.Fields(c.text()), " ")
	if !strings.Contains(got, long) || !strings.Contains(got, "y yes any other key cancels") {
		t.Fatal(got)
	}
	if n := len(strings.Split(c.text(), "\n")); n != 14 {
		t.Fatal("height", n)
	}
}

// type sends text one key at a time, as a terminal would.
func (c *console) typeText(text string) {
	for _, r := range text {
		key := string(r)
		msg := tea.KeyPressMsg{Code: r, Text: key}
		if r == ' ' {
			msg = tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
		}
		c.update(msg)
	}
}

func (c *console) space() { c.update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}) }

func TestWorkClosesMarkedTickets(t *testing.T) {
	c := newConsole(t)
	plan := func(id, title string) map[string]any {
		return map[string]any{"id": id, "title": title, "issue_type": "task", "status": "open", "revision": "3"}
	}
	c.write("web/issues.json", tickets(t, plan("w-1", "Bad idea one"), plan("w-2", "Bad idea two"), plan("w-3", "Bad idea three"),
		map[string]any{"id": "w-4", "title": "Someone has it", "issue_type": "task", "status": "in_progress", "assignee": "pat"}))
	c.write("api/issues.json", tickets(t, plan("a-1", "Keep this")))
	c.m.tab = tabWork
	c.refresh()

	// Space on the heading marks the project's tickets, and moves on.
	c.choose("web   ·")
	c.space()
	if got := c.m.markCount(); got != 4 {
		t.Fatal("marked", got, c.text())
	}
	if got := c.text(); !strings.Contains(got, "● ") || !strings.Contains(got, "4 marked") || !strings.Contains(got, "x close") {
		t.Fatal(got)
	}
	// q is text while typing, and esc cancels without writing.
	c.press("x")
	if c.m.confirm == nil || len(c.m.confirm.actions) != 3 || !strings.Contains(c.m.confirm.ask, "1 other marked can't") {
		t.Fatal(c.m.confirm, c.text())
	}
	c.typeText("q")
	c.press("esc")
	if c.m.confirm != nil || c.writes("web") != "" || c.m.markCount() != 4 {
		t.Fatal("cancel still acted", c.writes("web"))
	}

	c.press("x")
	c.typeText("planner misread the spec")
	if got := c.text(); !strings.Contains(got, "reason, optional: planner misread the spec") {
		t.Fatal(got)
	}
	cmd := c.press("enter")
	if cmd == nil || !c.m.busy || c.m.marked != nil {
		t.Fatal("did not run")
	}
	c.update(cmd())
	writes := c.writes("web")
	for _, id := range []string{"w-1", "w-2", "w-3"} {
		want := "update|" + id + "|--if-revision|3|--if-assignee||--if-status|open|--status|closed|--append-notes|Closed from the Mola dashboard without doing it: planner misread the spec|"
		if !strings.Contains(writes, want) {
			t.Fatalf("missing %q in %q", want, writes)
		}
	}
	if strings.Contains(writes, "w-4") || c.writes("api") != "" || c.m.message != "Close: 3 done" {
		t.Fatal(writes, c.m.message)
	}

	// A reason that looks like a credential is refused before bd sees it.
	c.choose("a-1")
	c.press("x")
	c.typeText("token ghp_" + strings.Repeat("a", 36))
	c.update(c.press("enter")())
	if !strings.Contains(c.m.message, "secret") || c.writes("api") != "" {
		t.Fatal(c.m.message, c.writes("api"))
	}
}

func TestRunNowStartsOneWorkerPerFlow(t *testing.T) {
	c := newConsole(t)
	var launched [][]string
	launch = func(p *config.Project, args ...string) (string, error) {
		launched = append(launched, append([]string{filepath.Base(p.Dir)}, args...))
		return filepath.Join(p.Dir, ".mola/logs/x.log"), nil
	}
	t.Cleanup(func() { launch = startDetached })
	ready := func(id string) map[string]any {
		return map[string]any{"id": id, "title": id, "issue_type": "bug", "status": "open", "labels": []string{"approved"}}
	}
	c.write("web/issues.json", tickets(t, ready("w-1"), ready("w-2")))
	c.m.tab = tabWork
	c.refresh()
	c.press("*")
	cmd := c.decideBatch("n")
	c.update(cmd())
	if len(launched) != 1 || strings.Join(launched[0], " ") != "web poll fix" || !strings.Contains(c.m.message, "Started poll fix") {
		t.Fatal(launched, c.m.message)
	}

	// A manual flow asks for its inputs.
	c.write("api/flows/ask.yaml", "steps:\n  s: {shell: 'true'}\n")
	c.m.sites[0].eng.Project, _ = config.Load(filepath.Join(c.root, "api"))
	c.m.tab = tabFlows
	c.m.marked = nil
	c.refresh()
	c.choose("ask   ·")
	c.press("n")
	c.typeText("q=why is it slow n=2")
	c.update(c.press("enter")())
	if got := strings.Join(launched[1], "|"); got != "api|run|ask|-set|q=why is it slow|-set|n=2" {
		t.Fatal(got, c.m.message)
	}
}

func (c *console) decideBatch(key string) tea.Cmd {
	c.t.Helper()
	c.press(key)
	if c.m.confirm == nil {
		c.t.Fatalf("%s did not ask:\n%s", key, c.text())
	}
	cmd := c.press("y")
	if cmd == nil {
		c.t.Fatalf("%s did not run", key)
	}
	return cmd
}

func TestParseSets(t *testing.T) {
	got, err := parseSets("  issue=a-1 question=why is  it slow n=2 ")
	if err != nil || strings.Join(got, "|") != "issue=a-1|question=why is it slow|n=2" {
		t.Fatal(got, err)
	}
	if _, err := parseSets("hello a=1"); err == nil {
		t.Fatal("accepted text without a key")
	}
	if got, err := parseSets(""); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
}
