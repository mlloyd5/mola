package engine

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/store"
)

// setup writes a project with one flow and returns an engine for it.
func setup(t *testing.T, flowYAML string) (*Engine, *config.Flow) {
	t.Helper()
	dir := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(dir, "flows"), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "mola.yaml"), []byte("agents:\n  dry: {harness: echo}\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "flows", "f.yaml"), []byte(flowYAML), 0o644))
	p, err := config.Load(dir)
	must(t, err)
	st, err := store.Open(filepath.Join(p.Settings.StateDir, "mola.db"))
	must(t, err)
	t.Cleanup(func() { st.Close() })
	return &Engine{Project: p, Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, p.Flows["f"]
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func runFlow(t *testing.T, e *Engine, fl *config.Flow, data map[string]any) (*store.Run, []store.StepRecord) {
	t.Helper()
	r, err := e.Run(context.Background(), fl, event.Event{ID: "e1", Data: data})
	must(t, err)
	_, steps, err := e.Store.GetRun(context.Background(), r.ID)
	must(t, err)
	return r, steps
}

func TestPromptTemplateAndJSON(t *testing.T) {
	e, fl := setup(t, `
steps:
  ask:
    agent: dry
    prompt: '{"greeting": "hi {{ .Event.name }}"}'
    output: json
    next: check
  check:
    gate: test "{{ .Steps.ask.JSON.greeting }}" = "hi ada"
    then: done
    else: fail
`)
	r, steps := runFlow(t, e, fl, map[string]any{"name": "ada"})
	if r.Status != store.StatusSucceeded || len(steps) != 2 {
		t.Fatalf("status=%s err=%s steps=%d", r.Status, r.Error, len(steps))
	}
}

func TestGateLoopWithMaxVisits(t *testing.T) {
	e, fl := setup(t, `
steps:
  work:
    agent: dry
    prompt: attempt {{ .Steps.work.Visits }}
    max_visits: 3
    next: ok
  ok:
    gate: exit 1
    then: done
    else: work
`)
	r, steps := runFlow(t, e, fl, nil)
	if r.Status != store.StatusLimit {
		t.Fatalf("want limit, got %s (%s)", r.Status, r.Error)
	}
	if len(steps) != 6 || steps[4].Output != "attempt 3" {
		t.Fatalf("unexpected steps: %d, last work output %q", len(steps), steps[4].Output)
	}
}

func TestMaxStepsLimit(t *testing.T) {
	e, fl := setup(t, `
limits: {max_steps: 5}
steps:
  a: {shell: "true", next: b}
  b: {shell: "true", next: a}
`)
	r, steps := runFlow(t, e, fl, nil)
	if r.Status != store.StatusLimit || len(steps) != 5 {
		t.Fatalf("status=%s steps=%d", r.Status, len(steps))
	}
}

func TestScoreGoalReached(t *testing.T) {
	e, fl := setup(t, `
steps:
  try: {shell: "true", next: score}
  score:
    score: 'n=$(cat $MOLA_RUN_DIR/n 2>/dev/null || echo 0); n=$((n+1)); echo $n > $MOLA_RUN_DIR/n; echo $n'
    goal: ">= 3"
    then: done
    else: try
`)
	r, steps := runFlow(t, e, fl, nil)
	if r.Status != store.StatusSucceeded || len(steps) != 6 || *steps[5].Score != 3 {
		t.Fatalf("status=%s steps=%d", r.Status, len(steps))
	}
}

func TestScorePlateau(t *testing.T) {
	e, fl := setup(t, `
steps:
  try: {shell: "true", next: score}
  score:
    score: |
      echo '{"score": 0.5}'
    goal: ">= 0.9"
    patience: 2
    then: done
    else: try
`)
	r, steps := runFlow(t, e, fl, nil)
	// 0.5 (best), 0.5 (no improvement 1), 0.5 (no improvement 2) → plateau
	if r.Status != store.StatusPlateau || len(steps) != 6 {
		t.Fatalf("status=%s err=%s steps=%d", r.Status, r.Error, len(steps))
	}
}

func TestScoreMinimizeAndRegress(t *testing.T) {
	e, fl := setup(t, `
steps:
  try: {shell: "true", next: score}
  score:
    score: 'n=$(cat $MOLA_RUN_DIR/n 2>/dev/null || echo 0); n=$((n+1)); echo $n > $MOLA_RUN_DIR/n; [ $n = 2 ] && echo 9 || echo $((10-n))'
    minimize: true
    goal: "<= 7"
    then: done
    else: try
    regress: revert
  revert: {shell: echo reverted, next: try}
`)
	// scores: 9 (best), 9 (equal, not regress), 7 → goal
	r, steps := runFlow(t, e, fl, nil)
	if r.Status != store.StatusSucceeded {
		t.Fatalf("status=%s err=%s", r.Status, r.Error)
	}
	for _, s := range steps {
		if s.Step == "revert" {
			t.Fatalf("unexpected regress on equal score")
		}
	}
}

func TestShellFailureFailsRun(t *testing.T) {
	e, fl := setup(t, "steps:\n  a: {shell: 'echo boom >&2; exit 3'}\n")
	r, _ := runFlow(t, e, fl, nil)
	if r.Status != store.StatusFailed {
		t.Fatalf("status=%s", r.Status)
	}
}

func TestExtractJSON(t *testing.T) {
	for _, in := range []string{
		`{"a":1}`,
		"Here you go:\n```json\n{\"a\":1}\n```\nthanks",
		`Sure! {"a":1} hope that helps`,
	} {
		v, err := extractJSON(in)
		if err != nil || v.(map[string]any)["a"] != float64(1) {
			t.Fatalf("extractJSON(%q) = %v, %v", in, v, err)
		}
	}
}

// mola ticket in a worktree or another workdir finds the scheduler's store
// through MOLA_PROJECT.
func TestStepsGetProject(t *testing.T) {
	dir := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(dir, "flows"), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "mola.yaml"), []byte(`agents:
  env: {harness: env}
harnesses:
  env: {command: [sh, -c, 'cat >/dev/null; printf %s "$MOLA_PROJECT"']}
`), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "flows", "f.yaml"), []byte(`steps:
  sh: {shell: 'printf %s "$MOLA_PROJECT"', next: ask}
  ask: {agent: env, prompt: x}
`), 0o644))
	p, err := config.Load(dir)
	must(t, err)
	st, err := store.Open(filepath.Join(p.Settings.StateDir, "mola.db"))
	must(t, err)
	t.Cleanup(func() { st.Close() })
	e := &Engine{Project: p, Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	r, steps := runFlow(t, e, p.Flows["f"], nil)
	if r.Status != store.StatusSucceeded || len(steps) != 2 {
		t.Fatalf("status=%s err=%s steps=%d", r.Status, r.Error, len(steps))
	}
	for _, s := range steps {
		if s.Output != p.Dir || !filepath.IsAbs(s.Output) {
			t.Errorf("%s: MOLA_PROJECT=%q, want %q", s.Step, s.Output, p.Dir)
		}
	}
}

// The system limits the size of a process's environment, so a large event
// would keep every step from starting. It is in MOLA_EVENT_FILE either way.
func TestLargeEventRuns(t *testing.T) {
	// One mola can run inside another's step.
	t.Setenv("MOLA_EVENT", "the outer run's")
	e, fl := setup(t, `steps:
  s: {shell: 'printf "%s|%s" "$MOLA_EVENT" "$(wc -c < "$MOLA_EVENT_FILE" | tr -d " ")"'}
`)
	for _, size := range []int{10, 2 << 20} {
		r, steps := runFlow(t, e, fl, map[string]any{"description": strings.Repeat("x", size)})
		if r.Status != store.StatusSucceeded || len(steps) != 1 {
			t.Fatalf("%d bytes: status=%s err=%s", size, r.Status, r.Error)
		}
		event, n, _ := strings.Cut(steps[0].Output, "|")
		if want := size < 1000; (event != "") != want || strings.Contains(event, "outer") {
			t.Errorf("%d bytes: MOLA_EVENT is %.80q", size, event)
		}
		if got, _ := strconv.Atoi(n); got < size {
			t.Errorf("%d bytes: MOLA_EVENT_FILE holds %s", size, n)
		}
	}
}

func TestMissingWorkdirIsNamed(t *testing.T) {
	e, fl := setupProject(t, "harnesses: {cat: {command: [cat]}}\nagents: {a: {harness: cat, workdir: gone}}\n", "steps:\n  s: {agent: a, prompt: hi}\n")
	r, _ := runFlow(t, e, fl, nil)
	if want := "the directory " + filepath.Join(e.Project.Dir, "gone") + " doesn't exist"; !strings.Contains(r.Error, want) {
		t.Fatal(r.Error)
	}
}
