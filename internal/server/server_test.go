package server

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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

// flaky fails while its error is set.
type flaky struct {
	offline
	err atomic.Pointer[string]
}

func (f *flaky) Interval() time.Duration { return 5 * time.Millisecond }
func (f *flaky) Poll(context.Context, string) ([]event.Event, string, error) {
	if e := f.err.Load(); e != nil {
		return nil, "", errors.New(*e)
	}
	return nil, "", nil
}

// Whoever watches the dashboard doesn't read serve's log, so what stops a flow
// is recorded until the flow works again or serve ends.
func TestServeRecordsPollErrors(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.DiscardHandler)
	s := Server{Engine: &engine.Engine{Project: &config.Project{}, Store: st, Log: log}, Log: log}
	p := &flaky{}
	reaches := func(want string) {
		t.Helper()
		var got map[string]store.PollError
		for range 1000 {
			if got, err = st.PollErrors(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got["f"].Error == want {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("got %v, want %q", got, want)
	}
	why := "config changed since mola started"
	// An earlier serve was killed.
	if err := st.PollFailed(t.Context(), "f", "old", time.Hour); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() { defer close(ended); s.loop(ctx, &config.Flow{Name: "f"}, p) }()
	reaches("")
	p.err.Store(&why)
	reaches(why)
	p.err.Store(nil)
	reaches("")
	p.err.Store(&why)
	reaches(why)
	cancel()
	<-ended
	reaches("")
	// One that was killed can't take its error back, so it doesn't last.
	if err := st.PollFailed(t.Context(), "f", why, -time.Hour); err != nil {
		t.Fatal(err)
	}
	reaches("")
}

// once has one event.
type once struct{ offline }

func (once) Interval() time.Duration { return time.Hour }
func (once) Poll(_ context.Context, cursor string) ([]event.Event, string, error) {
	if cursor != "" {
		return nil, cursor, nil
	}
	return []event.Event{{ID: "a"}}, "done", nil
}

// A run can take hours, and says itself that the flow works again.
func TestPollErrorGoesWhenARunStarts(t *testing.T) {
	root := t.TempDir()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(os.Mkdir(filepath.Join(root, "flows"), 0o700))
	check(os.WriteFile(filepath.Join(root, "mola.yaml"), []byte("agents: {}"), 0o600))
	check(os.WriteFile(filepath.Join(root, "flows/f.yaml"), []byte("steps:\n  s: {shell: 'touch started; while [ ! -e go ]; do sleep 0.05; done', timeout: 1m}"), 0o600))
	p, err := config.Load(root)
	check(err)
	st, err := store.Open(filepath.Join(root, "db"))
	check(err)
	defer st.Close()
	check(st.PollFailed(t.Context(), "f", "network is down", time.Hour))
	log := slog.New(slog.DiscardHandler)
	s := Server{Engine: &engine.Engine{Project: p, Store: st, Log: log}, Log: log}
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() { defer close(ended); s.loop(ctx, p.Flows["f"], once{}) }()
	defer func() { cancel(); <-ended }()
	for range 1000 {
		if _, err = os.Stat(filepath.Join(root, "started")); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	check(err)
	got, err := st.PollErrors(t.Context())
	check(err)
	if len(got) > 0 {
		t.Error("while it runs:", got)
	}
	check(os.WriteFile(filepath.Join(root, "go"), nil, 0o600))
}

// While its files differ from what serve loaded, a flow with hooks can't run,
// whatever the poll says. So the reason stays where it is.
func TestPollErrorStaysWhileTheConfigHasChanged(t *testing.T) {
	root := t.TempDir()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(os.Mkdir(filepath.Join(root, "flows"), 0o700))
	check(os.WriteFile(filepath.Join(root, "mola.yaml"), []byte("agents: {test: {harness: echo}}"), 0o600))
	check(os.WriteFile(filepath.Join(root, "flows/f.yaml"), []byte("steps:\n  s: {agent: test, prompt: hi, after: [{name: h, run: 'true'}]}"), 0o600))
	p, err := config.Load(root)
	check(err)
	st, err := store.Open(filepath.Join(root, "db"))
	check(err)
	defer st.Close()
	log := slog.New(slog.DiscardHandler)
	s := Server{Engine: &engine.Engine{Project: p, Store: st, Log: log}, Log: log}
	check(os.WriteFile(filepath.Join(root, "flows/f.yaml"), []byte("steps: {}"), 0o600))
	for range 2 { // the event is new, and then it waits
		_, err := s.poll(t.Context(), p.Flows["f"], once{}, func() { t.Error("said that it works") })
		if err == nil || !strings.Contains(err.Error(), "config changed since mola started") {
			t.Fatal(err)
		}
	}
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
