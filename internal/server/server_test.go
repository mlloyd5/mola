package server

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/store"
)

type offline struct{}

func (offline) Interval() time.Duration { return time.Second }
func (offline) Poll(context.Context, string) ([]event.Event, string, error) {
	return nil, "", errors.New("offline")
}

func TestRestartDrainsBeforePolling(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(os.Mkdir(filepath.Join(root, "flows"), 0700))
	check(os.WriteFile(filepath.Join(root, "mola.yaml"), []byte("agents: {test: {harness: echo}}"), 0600))
	check(os.WriteFile(filepath.Join(root, "flows/f.yaml"), []byte("steps:\n  s: {agent: test, prompt: '{{ .Event.value }}'}"), 0600))
	p, err := config.Load(root)
	check(err)
	path := filepath.Join(root, "db")
	st, err := store.Open(path)
	check(err)
	check(st.Enqueue(ctx, "f", "", "cursor", []event.Event{{ID: "a", Data: map[string]any{"value": "one"}}, {ID: "b", Data: map[string]any{"value": "two"}}}))
	check(st.Close())
	st, err = store.Open(path)
	check(err)
	defer st.Close()
	s := Server{Engine: &engine.Engine{Project: p, Store: st, Log: slog.Default()}}
	runs, err := s.PollOnce(ctx, p.Flows["f"], offline{})
	if err == nil || err.Error() != "offline" || len(runs) != 2 || runs[0].EventID != "a" || runs[1].EventID != "b" || runs[1].Status != store.StatusSucceeded {
		t.Fatal(runs, err)
	}
	runs, _ = s.PollOnce(ctx, p.Flows["f"], offline{})
	if len(runs) != 0 {
		t.Fatal("duplicate execution")
	}
	// A step timeout is ambiguous even when the surrounding poll context
	// is still healthy. Never retry that external command by default.
	check(st.Enqueue(ctx, "f", "cursor", "cursor2", []event.Event{{ID: "timeout"}}))
	step := p.Flows["f"].Step("s")
	step.Kind, step.Shell, step.Timeout = config.KindShell, "sleep 5", config.Duration(50*time.Millisecond)
	runs, _ = s.PollOnce(ctx, p.Flows["f"], offline{})
	pending, err := st.Inbox(ctx)
	check(err)
	if len(runs) != 1 || len(pending) != 1 || pending[0].State != "review" || pending[0].RunID != runs[0].ID {
		t.Fatal(runs, pending)
	}
}
