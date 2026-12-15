package engine

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
)

func TestSharedMeasurementLockAndExternalInputs(t *testing.T) {
	e, fl, _ := experimentFixture(t)
	ctx := t.Context()
	st := fl.Step("attempt")
	pa := st.Parallel
	dir := t.TempDir()
	lock := filepath.Join(dir, "benchmark.lock")
	f, err := os.OpenFile(lock, os.O_CREATE|os.O_RDWR, 0600)
	must(t, err)
	defer f.Close()
	must(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX))
	e.Project.Settings.MeasurementLock = lock
	st.Timeout = config.Duration(100 * time.Millisecond)
	pa.MeasureSeed = true
	manifest := filepath.Join(dir, "fixture.lock")
	must(t, os.WriteFile(manifest, []byte("v1"), 0600))
	pa.EvaluationInputs = []string{manifest}
	r, _ := runFlow(t, e, fl, map[string]any{"delta": 1})
	if r.Status != store.StatusFailed || !strings.Contains(r.Error, "measurement lock") {
		t.Fatal(r)
	}
	must(t, syscall.Flock(int(f.Fd()), syscall.LOCK_UN))
	st.Timeout = 0
	r, _ = runFlow(t, e, fl, map[string]any{"delta": 1})
	wantSucceeded(t, r)
	must(t, os.WriteFile(manifest, []byte("v2"), 0600))
	if _, err = e.Promote(ctx, r.ID, 1); err == nil || !strings.Contains(err.Error(), "definition") {
		t.Fatal(err)
	}
	x, err := e.Store.Experiment(ctx, pa.Experiment)
	must(t, err)
	if x.Accepted != "" {
		t.Fatal(x)
	}
}

func TestTaskClassSelection(t *testing.T) {
	e, fl := setupPool(t, "{pool: [a, b], strategy: round_robin, by_task: true}", `
task_class: text
steps:
 ask: {agent: p, prompt: hello}
`)
	for i, class := range []string{"text", "code", "text"} {
		fl.TaskClass = class
		r, _ := runFlow(t, e, fl, nil)
		wantSucceeded(t, r)
		if got := pulls(t, e, r.ID)[0].Arm; got != []string{"a", "a", "b"}[i] {
			t.Fatal(class, got)
		}
	}
	_, stats, err := e.PoolStatsForClass(t.Context(), "p", "code")
	must(t, err)
	if stats[0].Pulls != 1 || stats[1].Pulls != 0 {
		t.Fatal(stats)
	}
}

func TestArtifactSymlinkDoesNotOverwrite(t *testing.T) {
	e, fl := setup(t, `steps:
 first: {shell: 'ln -s "$MOLA_EVENT_FILE" "$MOLA_RUN_DIR/002-second.out"', next: second}
 second: {shell: echo result}
`)
	r, steps := runFlow(t, e, fl, nil)
	if r.Status != store.StatusFailed || !strings.Contains(r.Error, "step output") || steps[1].Output != "result\n" {
		t.Fatal(r, steps)
	}
	b, err := os.ReadFile(filepath.Join(e.Project.Settings.StateDir, "runs", r.ID, "event.json"))
	must(t, err)
	if string(b) != "{}" {
		t.Fatal("overwrote event")
	}
}
