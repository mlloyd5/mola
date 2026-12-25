package main

import (
	"fmt"
	"image/color"
	"math"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/mlloyd5/mola/internal/harness"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// Every size keeps the lines inside the screen, and time and cost on it.
func TestRowsKeepTimeAndCost(t *testing.T) {
	c := newConsole(t)
	c.m.tab = tabRuns
	c.m.screen = snapshot{rows: []entry{
		{key: "1", label: strings.Repeat("long ", 40), word: "long", tail: spent(1500*time.Millisecond, 1.25, true)},
		{key: "2", label: "short", tail: spent(75*time.Second, 12.5, false)},
	}}
	for _, width := range []int{60, 80, 110, 160} {
		for _, marked := range []map[string]mark{nil, {"1": {}}} {
			c.m.width, c.m.marked = width, marked
			got := c.text()
			contains(t, got, "1.5s", "$1.2500", "1m15s", "$12.5000+?")
			for _, line := range strings.Split(got, "\n") {
				if ansi.StringWidth(line) > width {
					t.Errorf("%d columns: %q", width, line)
				}
			}
		}
	}
}

func TestTabsFitTheWidth(t *testing.T) {
	c := newConsole(t)
	for _, width := range []int{40, 79, 80, 87, 88, 110} {
		for tab := range screens {
			c.m.width, c.m.tab = width, tab
			bar := ansi.Strip(c.m.tabBar())
			if ansi.StringWidth(bar) > width {
				t.Errorf("%d columns: %q", width, bar)
			}
			if width >= 80 && (!strings.Contains(bar, fmt.Sprintf("[%d %s]", tab+1, screens[tab])) || !strings.Contains(bar, "9 Pools")) {
				t.Errorf("%d columns: %q", width, bar)
			}
			if !strings.Contains(bar, screens[tab]) {
				t.Errorf("%d columns: no %s in %q", width, screens[tab], bar)
			}
		}
	}
}

// luminance and contrast are as WCAG defines them.
func luminance(c color.Color) float64 {
	r, g, b, _ := c.RGBA()
	part := func(v uint32) float64 {
		x := float64(v) / 0xffff
		if x <= 0.04045 {
			return x / 12.92
		}
		return math.Pow((x+0.055)/1.055, 2.4)
	}
	return 0.2126*part(r) + 0.7152*part(g) + 0.0722*part(b)
}

func contrast(a, b color.Color) float64 {
	x, y := luminance(a), luminance(b)
	return (max(x, y) + 0.05) / (min(x, y) + 0.05)
}

func TestColorsFollowTheBackground(t *testing.T) {
	c := newConsole(t)
	for _, bg := range []string{"#FFFFFF", "#000000", "#1E1E2E", "#FAF4ED"} {
		back := lipgloss.Color(bg)
		c.update(tea.BackgroundColorMsg{Color: back})
		p := c.m.colors()
		for name, s := range map[string]lipgloss.Style{"accent": p.accent, "muted": p.muted, "bad": p.bad, "warn": p.warn, "good": p.good} {
			if r := contrast(s.GetForeground(), back); r < 4.5 {
				t.Errorf("%s on %s has contrast %.1f", name, bg, r)
			}
		}
		if r := contrast(p.highlight.GetForeground(), p.highlight.GetBackground()); r < 4.5 {
			t.Errorf("the selected row on %s has contrast %.1f", bg, r)
		}
	}
}

func TestTitleCountsWhatWaits(t *testing.T) {
	c := newConsole(t)
	c.m.tab = tabWork
	c.refresh()
	if got := c.m.View().WindowTitle; got != "mola" {
		t.Error(got)
	}
	c.create("web", ticketdb.New{Title: "One", Type: "task"})
	c.create("api", ticketdb.New{Title: "Two", Type: "task"})
	c.refresh()
	if got := c.m.View().WindowTitle; got != "mola: 2 need you" {
		t.Error(got)
	}
}

// The selected row's text stands beside the list when there is room, and
// enter opens the same text when there is not.
func TestPaneOrEnter(t *testing.T) {
	c := newConsole(t)
	c.m.tab = tabWork
	c.create("web", ticketdb.New{Title: "Visible", Type: "task", Description: "the words of the description"})
	c.refresh()
	c.choose("Visible")
	for width, want := range map[int]bool{109: false, 110: true, 160: true} {
		if c.m.width = width; strings.Contains(c.text(), "the words of the description") != want {
			t.Errorf("%d columns, pane %v:\n%s", width, want, c.text())
		}
	}
	c.m.width = 80
	c.press("enter")
	contains(t, c.text(), "the words of the description")
}

func TestFilterKeepsHeadingsAndMarks(t *testing.T) {
	c, tk := onWork(t, "Export the report", "Fix the button")
	c.mark("Export the report")
	c.press("/")
	c.typeText("button qqqqq") // q is a letter here, and more of them than a ticket ID has
	if got := c.text(); !strings.Contains(got, "/button qqqqq") || !strings.Contains(got, "No row has") {
		t.Fatal(got)
	}
	for range 5 {
		c.update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
	c.press("enter")
	got := c.text()
	if strings.Contains(got, "Export the report") || !strings.Contains(got, tk[1].ID) || !strings.Contains(got, "web   ·") {
		t.Fatal(got)
	}
	c.marks(1)
	// The selection is a row that can be seen.
	if r := c.m.rows()[c.m.pos]; strings.Contains(r.label, "Export") {
		t.Fatal(r.label)
	}
	c.press("esc") // the marks, then the filter
	c.press("esc")
	contains(t, c.text(), "Export the report", "Fix the button")
}

func TestHelpSaysWhyNot(t *testing.T) {
	c := newConsole(t)
	c.m.tab, c.m.height = tabWork, 60
	c.create("web", ticketdb.New{Title: "Odd", Type: "chore"}) // no route takes it
	c.refresh()
	c.choose("Odd")
	why := c.m.rows()[c.m.pos].why("n")
	if why == "" {
		t.Fatal("nothing says why n is missing")
	}
	c.press("n")
	if c.m.confirm != nil || !strings.Contains(c.m.message, why[1:]) {
		t.Errorf("n said %q, want %q", c.m.message, why)
	}
	c.press("?")
	got := strings.Join(strings.Fields(c.text()), " ")
	contains(t, got, "This row:", "Not now", "start: "+why, "close: nobody should do it", "Everywhere", "quit; workers you started go on")
}

func TestSigns(t *testing.T) {
	refused := store.HookResult{Step: "s", On: "after", Name: "tests", Status: store.HookRefused, Reason: "3 failed"}
	fixed := refused
	fixed.Status, fixed.Reason = store.HookPass, ""
	broken := store.HookResult{Step: "s", On: "before", Name: "clean", Status: store.HookBroken, Reason: "no such file"}
	for name, x := range map[string]struct {
		did   map[int]work
		words string
		lines []string
	}{
		"nothing":        {map[int]work{1: {calls: []store.Invocation{{Outcome: string(harness.OK)}}}}, "", nil},
		"satisfied hook": {map[int]work{1: {hooks: []store.HookResult{refused}}, 2: {hooks: []store.HookResult{fixed}}}, "", nil},
		"refused hook":   {map[int]work{1: {hooks: []store.HookResult{refused}}}, "hook refused", []string{"tests refused: 3 failed"}},
		"broken hook":    {map[int]work{1: {hooks: []store.HookResult{broken}}}, "hook broken", []string{"clean broken: no such file"}},
		"limit":          {map[int]work{1: {calls: []store.Invocation{{Step: "s", Outcome: string(harness.LimitTurns), Detail: "30 turns"}}}}, "hit a limit", []string{"30 turns"}},
		"violation":      {map[int]work{1: {calls: []store.Invocation{{Step: "s", Outcome: string(harness.Violation)}}}}, "violation", []string{"violation"}},
		"denials": {map[int]work{1: {calls: []store.Invocation{{Step: "s", Outcome: string(harness.OK), Denials: []string{"Bash(rm)", "Write"}}}}},
			"2 tool calls refused", []string{"Bash(rm)", "Write"}},
	} {
		got := readSigns(x.did)
		if words := strings.Join(got.words, ", "); words != x.words || len(x.lines) == 0 && len(got.lines) > 0 {
			t.Errorf("%s: %q %q", name, words, got.lines)
		}
		contains(t, strings.Join(got.lines, "\n"), x.lines...)
	}
}

// A timeline shows hooks around the calls they ran for, and s on a live run
// asks before it stops that run.
func TestTimelineHooksAndStop(t *testing.T) {
	c := newConsole(t)
	ctx, db := t.Context(), c.m.eng.Store
	run := &store.Run{ID: "live-1", Flow: "fix", Event: "{}", Status: store.StatusRunning, StartedAt: time.Now()}
	c.check(db.CreateRun(ctx, run))
	for _, h := range []store.HookResult{{Name: "clean", On: "before", Status: store.HookPass}, {Name: "tests", On: "after", Status: store.HookRefused, Reason: "3 failed"}} {
		h.RunID, h.Seq, h.Branch, h.Step, h.Level, h.Attempt = run.ID, 1, -1, "s", "step", 1
		c.check(db.StartHook(ctx, h))
		c.check(db.EndHook(ctx, h))
	}
	c.check(db.StartInvocation(ctx, store.Invocation{RunID: run.ID, Seq: 1, Branch: -1, Step: "s", Agent: "coder", Harness: "echo"}))
	c.check(db.EndInvocation(ctx, store.Invocation{RunID: run.ID, Seq: 1, Branch: -1, Step: "s", Agent: "coder", Outcome: string(harness.LimitTurns), Turns: 30, Denials: []string{"Bash(rm)"}}))
	c.check(db.AddStep(ctx, &store.StepRecord{RunID: run.ID, Seq: 1, Step: "s", Kind: "prompt", Status: "ok", StartedAt: time.Now(), FinishedAt: time.Now()}))
	c.m.tab, c.m.height = tabRuns, 40
	c.refresh()
	c.choose("fix")
	c.press("enter")
	c.refresh()
	got := c.text()
	contains(t, got, "hook before clean", "hook after tests", "3 failed", "30 turns", "1 tool call refused")
	if before, call, after := strings.Index(got, "hook before"), strings.Index(got, "coder"), strings.Index(got, "hook after"); before > call || call > after {
		t.Error("out of order:\n", got)
	}

	c.press("esc")
	c.check(db.StartStep(ctx, run.ID, 2, "t", "shell", 1, time.Now()))
	c.m.tab = tabLive
	c.refresh()
	c.choose("fix")
	c.ask("s")
	contains(t, c.text(), "Stop run live-1 of fix?")
	c.yes()
	contains(t, c.text(), "stopping", "Asked run live-1 to stop")
	c.choose("fix")
	if c.press("s"); c.m.confirm != nil {
		t.Error("a run that is stopping can be stopped again")
	}
}

// Attention says how long each thing has waited, the oldest first within a
// kind, and does not show plain text from a failed run as terminal codes.
func TestAttentionWaits(t *testing.T) {
	c := newConsole(t)
	c.finish(c.m.eng.Store, "r1", "", "{}", store.StatusFailed, "stopped \x1b[31mred")
	got := c.refresh()
	contains(t, got, "failed", "now")
	if strings.Contains(c.m.View().Content, "\x1b[31mred") {
		t.Error("a run's text reached the terminal as it was")
	}
	c.m.screen.at = time.Now()
	w := &waiting{at: time.Now(), names: 4}
	e := w.put(rankFailed, "failed", c.m.sites[0], "what", time.Now().Add(-200*time.Minute), "why")
	if !strings.Contains(e.label, "3h") {
		t.Error(e.label)
	}
}

// A worker's log says who started it.
func TestLogSaysWhoStartedIt(t *testing.T) {
	if got := (operator{}).from(); got == onDashboard {
		t.Error("a command says", got)
	}
	if got := (operator{site: "web"}).from(); got != onDashboard {
		t.Error("the dashboard says", got)
	}
}

// A cost is known only if every call reported its own, whether or not the run
// has finished.
func TestCostOfACallThatDidNotReportIt(t *testing.T) {
	c, tk := onWork(t, "Export the report")
	eng, err := c.m.sites[1].engine()
	c.check(err)
	ctx, db := t.Context(), eng.Store
	run := &store.Run{ID: "cut-1", Flow: "fix", Event: `{"issue":"` + tk[0].ID + `"}`, Status: store.StatusRunning, StartedAt: time.Now()}
	c.check(db.CreateRun(ctx, run))
	c.claim("web", tk[0].ID, run.ID)
	call := store.Invocation{RunID: run.ID, Seq: 1, Branch: -1, Step: "s", Agent: "coder", Harness: "claude-code", Outcome: "cancelled"}
	c.check(db.StartInvocation(ctx, call))
	c.check(db.EndInvocation(ctx, call))
	fin := time.Now()
	run.Status, run.Error, run.FinishedAt = store.StatusFailed, "stopped by operator", &fin
	c.check(db.FinishRun(ctx, run))
	c.refresh()
	c.choose(tk[0].ID)
	contains(t, c.text(), "$0.0000+?")
	c.m.eng, c.m.tab = eng, tabRuns
	c.refresh()
	contains(t, c.text(), "$0.0000+?")
	contains(t, strings.Join(runEvidence(eng, run.ID)(ctx), "\n"), "$0.0000+? ·")
}

// A list that shares the screen with the pane keeps what tells its rows apart.
func TestNarrowListKeepsNames(t *testing.T) {
	c, tk := onWork(t, "Export the report", "Fix the button")
	eng, err := c.m.sites[1].engine()
	c.check(err)
	for i, id := range []string{"20261225-042028-dd6363", "20261225-042029-dd6364"} {
		c.finish(eng.Store, id, tk[i].ID+"@1", "{}", store.StatusFailed, "no")
		c.claim("web", tk[i].ID, id)
	}
	for _, width := range []int{80, 110, 120} {
		c.m.width, c.m.tab = width, tabWork
		c.m.unmark()
		c.refresh()
		c.m.selectRow(0) // its pane names no ticket
		contains(t, c.text(), tk[0].ID, tk[1].ID, "Export t", "Fix the", "1m0s")
		c.mark(tk[0].ID)
		c.m.selectRow(0)
		contains(t, c.text(), "●   failed", tk[0].ID, tk[1].ID, "Export t", "Fix the", "1m0s")
	}
	c.m.eng, c.m.tab, c.m.width = eng, tabRuns, 110
	c.refresh()
	for _, line := range strings.Split(c.text(), "\n") {
		if strings.Contains(line, "failed") && strings.Contains(line, "1m0s") && !strings.Contains(line, "20261225-04202") {
			t.Errorf("no run ID in %q", line)
		}
	}
	// Two runs of one flow differ only in their ID.
	for _, id := range []string{"20261225-050000-aaaaaa", "20261225-050000-bbbbbb"} {
		c.check(eng.Store.CreateRun(t.Context(), &store.Run{ID: id, Flow: "a-flow-with-a-long-name", Event: "{}", Status: store.StatusRunning, StartedAt: time.Now()}))
		c.check(eng.Store.StartStep(t.Context(), id, 1, "build", "shell", 1, time.Now()))
	}
	c.m.tab = tabLive
	c.refresh()
	c.m.selectRow(0)
	list := ""
	for _, line := range strings.Split(c.text(), "\n") {
		list += string([]rune(line)[:min(60, len([]rune(line)))]) + "\n" // not the pane
	}
	contains(t, list, "050000-aaaaaa  #1 b", "050000-bbbbbb  #1 b")
}

// In a timeline, the winner and refused calls come before what only describes
// a call.
func TestTimelineKeepsTheWinner(t *testing.T) {
	c := newConsole(t)
	s := &snapshot{run: "r", at: time.Now()}
	score := 57.0
	s.observed(c.m.eng, store.Observation{Seq: 1, Step: "try", Branch: 1, Agent: "double-step", Status: "ok", Started: s.at, Winner: true, Denied: 2, Score: &score, Turns: 6, Known: true})
	c.m.screen, c.m.run = *s, "r"
	for _, width := range []int{80, 110} {
		c.m.width = width
		contains(t, strings.Split(c.text(), "\n")[3], "★ winner", "$0.0000")
	}
	c.m.width = 80
	contains(t, c.text(), "2 tool calls refused")
}

// What a heading counts is about the rows under it, and is no reason to show
// them all.
func TestFilterByState(t *testing.T) {
	b, c := onPlans(t)
	b.ok("plan", "apply", "x", "-yes")
	ids := b.ids("x")
	b.ok("ticket", "close", ids["a"])
	c.refresh()
	c.press("/")
	c.typeText("ready")
	c.press("enter")
	got := c.text()
	contains(t, got, "x  applied", ids["b"])
	if strings.Contains(got, ids["a"]) || strings.Contains(got, ids["c"]) {
		t.Errorf("closed or blocked under /ready:\n%s", got)
	}
	// Its name does show them all, also with a word of a row under it.
	for filter, want := range map[string]int{"three": 3, "three blocked": 1} {
		c.m.filter = filter
		if rows := c.m.rows(); len(rows) != 2+want {
			t.Errorf("/%s shows %d rows, want %d", filter, len(rows), 2+want)
		}
	}
}

// An ID is often pasted.
func TestPasteIntoTheFilter(t *testing.T) {
	c, tk := onWork(t, "Export the report", "Fix the button")
	c.press("/")
	c.update(tea.PasteMsg{Content: " " + tk[1].ID + "\n"})
	contains(t, c.text(), "/"+tk[1].ID)
	if rows := c.m.rows(); len(rows) != 2 || c.m.rows()[c.m.pos].key != c.m.selected {
		t.Fatal(c.text())
	}
}
