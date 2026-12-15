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
		m := dashboard{ctx: ctx, eng: e, tab: tab, width: 88, height: 15}
		msg := m.Init()().(snapshot)
		check(msg.err)
		next, _ := m.Update(msg)
		view := next.View()
		plain := ansi.Strip(view.Content)
		if !view.AltScreen || !strings.Contains(plain, screens[tab]) || strings.Contains(plain, "private data") || strings.Contains(view.Content, "\x1b[2J") {
			t.Fatal(plain)
		}
		if tab == 0 && (!strings.Contains(plain, "branch 0") || !strings.Contains(plain, "active")) {
			t.Fatal(plain)
		}
		if tab == 1 && !strings.Contains(plain, "→") {
			t.Fatal(plain)
		}
		if lines := strings.Split(plain, "\n"); len(lines) != m.height {
			t.Fatalf("got %d lines", len(lines))
		}
	}
}

func TestDashboardPatchAndApproval(t *testing.T) {
	data := []byte("+text\x1b[2J\n")
	path := filepath.Join(t.TempDir(), "x.patch")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	c := &store.Candidate{Winner: true, Attempt: "abc", Experiment: "test", Patch: path, PatchSHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	m := dashboard{ctx: context.Background(), eng: &engine.Engine{Store: &store.Store{}}, width: 76, height: 12, tab: 4, screen: snapshot{tab: 4, rows: []entry{{key: "abc", candidate: c}}}}
	press := func(key rune) tea.Cmd {
		next, cmd := m.Update(tea.KeyPressMsg{Code: key, Text: string(key)})
		m = next.(dashboard)
		return cmd
	}
	press('d')
	if m.patch == nil || !strings.Contains(m.View().Content, "+text?") {
		t.Fatal(m.View().Content)
	}
	press('d')
	c.PatchSHA256 = "bad"
	press('d')
	if m.patch != nil || !strings.Contains(m.message, "SHA-256") {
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
