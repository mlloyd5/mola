package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
)

// stdoutOf returns what mola prints for args.
func stdoutOf(t *testing.T, args ...string) (string, error) {
	t.Helper()
	old := os.Stdout
	defer func() { os.Stdout = old }()
	f, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	os.Stdout = f
	runErr := run(args)
	b, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b), runErr
}

func TestHooksInTheCommandLine(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"mola.yaml": `agents: {a: {harness: echo, access: read}, b: {harness: echo}, p: {pool: [a, b]}}
checks:
  test: {run: "scripts/test.sh quick", timeout: 45m}
hooks:
  - {name: open, on: before, run: "echo zebra; exit 1", match: {access: read}}
`,
		"flows/f.yaml": `steps:
  try: {agent: b, prompt: hi, after: [{check: test, retries: 1}, {name: asked, check: "{{ .Event.check }}"}], next: two}
  two: {parallel: {agent: p, prompt: hi, branches: [{agent: a}, {agent: b}], select: judge, judge: b}}
`,
		"scripts/test.sh": "#!/bin/sh\ntest $MOLA_HOOK_ATTEMPT = 2 || { echo walrus; exit 1; }\n",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	got, err := stdoutOf(t, "-C", dir, "validate", "-v")
	want := `f/try (b)
  after   test (step, retries 1): check test, ` + dir + `/scripts/test.sh quick  [45m]
  after   asked (step): check {{ .Event.check }}
f/two (a)
  before  open (project): echo zebra; exit 1  [10m]
f/two (b): no hooks
f/two (judge b): no hooks
ok: 3 agents, 1 flows
`
	if err != nil || got != want {
		t.Fatalf("%v\n%s", err, got)
	}
	if got, err := stdoutOf(t, "-C", dir, "validate"); err != nil || got != "ok: 3 agents, 1 flows\n" {
		t.Fatal(got, err)
	}

	if err := run([]string{"-C", dir, "run", "f"}); err == nil || !strings.Contains(err.Error(), "reply is not JSON") {
		t.Fatal(err)
	}
	p, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(p.Settings.StateDir, "mola.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	runs, err := st.ListRuns(t.Context(), "f", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	got, err = stdoutOf(t, "-C", dir, "show", runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"1. try (prompt) refused → try",
		"error: after hook test refused the result: walrus\ncall: b · ok",
		"hook: after test · refused · exit 1  [",
		"hook: after test · pass · attempt 2  [",
		// Its call never started, so it has no line.
		"call: b1 b · ok",
		"hook: b0 before open · refused · exit 1  [",
		"      zebra\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	// Once in the step's error, and once in what echo made of the next prompt.
	if strings.Count(got, "walrus") != 2 {
		t.Errorf("reason repeated:\n%s", got)
	}

	var out bytes.Buffer
	if err := cmdCalls(t.Context(), st, []string{"-hooks", runs[0].ID}, &out); err != nil {
		t.Fatal(err)
	}
	var hooks []store.HookResult
	if err := json.Unmarshal(out.Bytes(), &hooks); err != nil || len(hooks) != 3 || hooks[0].Check != "test" || hooks[0].Reason != "walrus" || hooks[1].Attempt != 2 {
		t.Fatalf("%v %s", err, out.String())
	}

	// Refusals are part of memory, those of a step and those of a branch.
	for _, word := range []string{"walrus", "zebra"} {
		if got, err := stdoutOf(t, "-C", dir, "memory", "search", "-kind", "error", word); err != nil || !strings.Contains(got, word) {
			t.Errorf("%v %s", err, got)
		}
	}
}
