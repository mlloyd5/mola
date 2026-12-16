package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
)

func TestMissionControl(t *testing.T) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	check(err)
	defer db.Close()
	p, err := config.Load("../../examples/starter")
	check(err)
	e := &engine.Engine{Project: p, Store: db}
	now := time.Now()
	check(db.CreateRun(ctx, &store.Run{ID: "active", Flow: "ask", Event: "private data", Status: store.StatusRunning, StartedAt: now}))
	check(db.StartStep(ctx, "active", 1, "ask", "parallel", 1, now))
	check(db.StartInvocation(ctx, store.Invocation{RunID: "active", Seq: 1, Branch: 0, Agent: "cli\x1b[2J", Harness: "echo"}))
	timeline := snapshot{run: "active", at: now}
	check(timeline.read(ctx, e))
	if len(timeline.rows) != 2 || !strings.Contains(timeline.rows[0].label, "active") || !strings.Contains(timeline.rows[1].label, "b0") {
		t.Fatal(timeline)
	}
	for tab := range screens {
		m := dashboard{ctx: ctx, eng: e, sites: []*site{{name: "starter", dir: p.Dir, eng: e}}, tab: tab, width: 88, height: 15}
		msg := m.read()().(snapshot)
		check(msg.err)
		next, _ := m.Update(msg)
		view := next.View()
		plain := ansi.Strip(view.Content)
		if !view.AltScreen || !strings.Contains(plain, screens[tab]) || strings.Contains(plain, "private data") || strings.Contains(view.Content, "\x1b[2J") {
			t.Fatal(plain)
		}
		if tab == tabLive && (!strings.Contains(plain, "branch 0") || !strings.Contains(plain, "active")) {
			t.Fatal(plain)
		}
		if tab == tabFlows && !strings.Contains(plain, "→") {
			t.Fatal(plain)
		}
		if lines := strings.Split(plain, "\n"); len(lines) != m.height {
			t.Fatalf("got %d lines", len(lines))
		}
	}
}

func TestDashboardPatchAndApproval(t *testing.T) {
	data := []byte("+\ttext\x1b[2J\n")
	path := filepath.Join(t.TempDir(), "x.patch")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	c := &store.Candidate{Winner: true, Attempt: "abc", Experiment: "test", Patch: path, PatchSHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	m := dashboard{ctx: context.Background(), eng: &engine.Engine{Store: &store.Store{}}, width: 88, height: 12, tab: tabExperiments}
	m.screen = snapshot{tab: m.tab, rows: []entry{{key: "abc", candidate: c, actions: []action{promote(m.eng, c)}}}}
	press := func(key rune) tea.Cmd {
		next, cmd := m.Update(tea.KeyPressMsg{Code: key, Text: string(key)})
		m = next.(dashboard)
		return cmd
	}
	press('d')
	if m.text == nil || !strings.Contains(m.View().Content, "+    text?") {
		t.Fatal(m.View().Content)
	}
	press('d')
	c.PatchSHA256 = "bad"
	press('d')
	if m.text != nil || !strings.Contains(m.message, "SHA-256") {
		t.Fatal(m.message)
	}
	if press('p') != nil || m.confirm == nil {
		t.Fatal("no confirmation")
	}
	if press('n') != nil || m.confirm != nil {
		t.Fatal("didn't cancel")
	}
	press('p')
	if press('y') == nil || !m.busy {
		t.Fatal("approval did not schedule verification")
	}
}

// An older round's winner can't be promoted, so it must not be offered.
func TestOnlyCurrentWinnersOfferPromotion(t *testing.T) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	check(err)
	defer db.Close()
	_, err = db.OpenExperiment(ctx, store.Experiment{Name: "x", Flow: "f", Step: "s", Repo: "r", Base: "b", EvaluatorSHA256: "e"})
	check(err)
	score, now := 1.0, time.Now()
	winner := func(run string) store.Candidate {
		t.Helper()
		check(db.CreateRun(ctx, &store.Run{ID: run, Flow: "f", Event: "{}", Status: store.StatusRunning, StartedAt: now}))
		c := store.Candidate{RunID: run, Seq: 1, Experiment: "x", Attempt: run + ":1:0", Winner: true, Agent: "a", Score: &score, Patch: "p", PatchSHA256: "d"}
		check(db.AddStep(ctx, &store.StepRecord{RunID: run, Seq: 1, Step: "s", Kind: "parallel", StartedAt: now, FinishedAt: now}, c))
		return c
	}
	offers := func() map[string]bool {
		t.Helper()
		s := snapshot{tab: tabExperiments, at: now}
		check(s.read(ctx, &engine.Engine{Project: &config.Project{}, Store: db}))
		out := map[string]bool{}
		for _, r := range s.rows {
			if r.candidate != nil {
				out[r.candidate.RunID] = len(r.actions) == 1
			}
		}
		return out
	}
	first := winner("one")
	winner("two")
	if got := offers(); !got["one"] || !got["two"] {
		t.Fatal("current winners should be offered", got)
	}
	check(db.Accept(ctx, first))
	if got := offers(); got["one"] || got["two"] {
		t.Fatal("offered an accepted or outdated winner", got)
	}
}
