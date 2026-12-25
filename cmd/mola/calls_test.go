package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/secret"
	"github.com/mlloyd5/mola/internal/store"
)

// callProject runs a flow whose first step has two branches with one prompt
// and whose second step hits a limit.
func callProject(t *testing.T) (*store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"mola.yaml": "agents: {c: {harness: claude-code}, e: {harness: echo}}\n",
		"flows/f.yaml": `steps:
  two: {parallel: {agent: e, count: 2, prompt: "same {{ .Event.who }}"}, next: x}
  x: {agent: c, prompt: "do it"}
`,
		"bin/claude": `#!/bin/sh
cat >/dev/null
echo '{"subtype":"error_max_turns","is_error":true,"num_turns":1,"session_id":"s1","errors":["Reached the maximum"],"permission_denials":[{"tool_name":"Bash"}]}'
exit 1
`,
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", filepath.Join(dir, "bin")+":"+os.Getenv("PATH"))
	if err := run([]string{"-C", dir, "run", "f", "-set", "who=ada"}); err == nil || !strings.Contains(err.Error(), "turn limit after 1 turn;") {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, ".mola", "mola.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	runs, err := st.ListRuns(t.Context(), "f", "", 1)
	if err != nil || len(runs) != 1 {
		t.Fatal(runs, err)
	}
	if err := run([]string{"-C", dir, "show", runs[0].ID}); err != nil {
		t.Fatal(err)
	}
	return st, runs[0].ID
}

// A prompt can quote an issue or web page, and a step name comes from a flow
// file. Neither may control the terminal.
func TestPrintedPromptsAreSafeText(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(filepath.Join(t.TempDir(), "mola.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.CreateRun(ctx, &store.Run{ID: "r", Flow: "f", Status: store.StatusRunning}); err != nil {
		t.Fatal(err)
	}
	text := "title\x1b]0;pwned\a\r\n\tif x {\n\x1b[2J\u009b8mhidden learned-canary-value\n"
	if err := st.StartInvocation(ctx, store.Invocation{RunID: "r", Seq: 1, Branch: -1, Step: "s\x1b[8m", Agent: "a", PromptHash: "h", Prompt: text}); err != nil {
		t.Fatal(err)
	}
	// Set after the prompt was saved.
	st.Secrets = secret.New([]string{"DEMO_PASSWORD=learned-canary-value"}, nil)
	var out bytes.Buffer
	if err := cmdCalls(ctx, st, []string{"-prompts", "r"}, &out); err != nil {
		t.Fatal(err)
	}
	want := "── 1. s?[8m · a  [sha256 h]\ntitle?]0;pwned?\n\tif x {\n?[2J?8mhidden [REDACTED:env DEMO_PASSWORD]\n\n"
	if got := out.String(); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestShowPrintsSafeText(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(filepath.Join(t.TempDir(), "mola.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	bad := "\x1b[2J"
	r := &store.Run{ID: "r", Flow: "f" + bad, EventID: "e" + bad, Status: store.StatusRunning}
	if err := st.CreateRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err := st.AddStep(ctx, &store.StepRecord{RunID: "r", Seq: 1, Step: "s" + bad, Next: "n" + bad, Output: "one\n\ttwo" + bad, Error: "line\nerr" + bad}); err != nil {
		t.Fatal(err)
	}
	if err := st.StartInvocation(ctx, store.Invocation{RunID: "r", Seq: 2, Branch: -1, Step: "u" + bad, Agent: "a"}); err != nil {
		t.Fatal(err)
	}
	done := time.Now()
	r.Status, r.Error, r.FinishedAt = store.StatusFailed, "run"+bad, &done
	if err := st.FinishRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	defer func() { os.Stdout = stdout }()
	if os.Stdout, err = os.Create(filepath.Join(t.TempDir(), "out")); err != nil {
		t.Fatal(err)
	}
	defer os.Stdout.Close()
	if err := cmdShow(ctx, st, "r", os.Stdout); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(os.Stdout.Name())
	if got := string(b); err != nil || strings.Contains(got, "\x1b") || strings.Count(got, "?[2J") != 8 || !strings.Contains(got, "   one\n   \ttwo?[2J") {
		t.Errorf("%v\n%q", err, got)
	}
}

func TestCallsAndPurge(t *testing.T) {
	st, id := callProject(t)
	ctx := t.Context()
	calls, err := st.Invocations(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	work{calls: calls[2:]}.show("", &out)
	if got := out.String(); !strings.HasPrefix(got, "call: c · limit_turns · 1 turn · 1 tool call refused · session s1  [") || !strings.HasSuffix(got, "      Reached the maximum\n") {
		t.Errorf("show: %s", got)
	}
	out.Reset()
	work{calls: []store.Invocation{{Outcome: "from_a_newer_mola", Detail: "why"}}}.show("step x: why", &out)
	if got := out.String(); !strings.Contains(got, "from_a_newer_mola") || strings.Contains(got, "why") {
		t.Errorf("show: %s", got)
	}

	printed := func(args ...string) string {
		t.Helper()
		out.Reset()
		if err := cmdCalls(ctx, st, append(args, id), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := printed(); !strings.Contains(got, `"outcome":"limit_turns"`) || !strings.Contains(got, `"session_id":"s1","turns":1,"detail":"Reached the maximum","denials":["Bash"]`) {
		t.Error(got)
	}
	if got := printed("-prompts"); strings.Count(got, "same ada") != 1 || !strings.Contains(got, "same prompt as 1. two · b") || !strings.Contains(got, "do it\n") {
		t.Error(got)
	}

	purge := func(answer string, args ...string) (string, error) {
		t.Helper()
		out.Reset()
		err := cmdPurge(ctx, st, args, strings.NewReader(answer), &out)
		return out.String(), err
	}
	for _, args := range [][]string{nil, {"-yes"}, {"-prompts", "extra"}, {"-prompts", "-before", "12/31/2026"}} {
		if _, err := purge("y\n", args...); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
	for _, answer := range []string{"", "n\n", "\n"} {
		if got, err := purge(answer, "-prompts"); err == nil || !strings.Contains(got, "text of 2 saved prompts (1 KB)?") {
			t.Errorf("%q: %q %v", answer, got, err)
		}
	}
	if got, err := purge("", "-prompts", "-before", "2020-01-01"); err != nil || got != "deleted the text of 0 prompts\n" {
		t.Error(got, err)
	}
	if got := printed("-prompts"); !strings.Contains(got, "do it") {
		t.Error("deleted without a yes")
	}
	if got, err := purge("y\n", "-prompts"); err != nil || !strings.HasSuffix(got, "deleted the text of 2 prompts\n") {
		t.Error(got, err)
	}
	if got := printed("-prompts"); strings.Contains(got, "do it") || !strings.Contains(got, "not saved") {
		t.Error(got)
	}
}

// What a holdout run measured, and which runs there are, must not reach the runs
// it is there to judge. It can look at itself, and the operator at everything.
func TestRunsCantSeeHoldoutRuns(t *testing.T) {
	b := newPlans(t)
	st, err := store.Open(filepath.Join(b.dir, ".mola/mola.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	fin := time.Now()
	for i, r := range []store.Run{{ID: "worker-1", Flow: "build"}, {ID: "secret-1", Flow: "measure", Profile: store.Profile{Holdout: true}}} {
		r.Status, r.Event, r.StartedAt = store.StatusRunning, "{}", fin.Add(time.Duration(i)*time.Second)
		if err := st.CreateRun(t.Context(), &r); err != nil {
			t.Fatal(err)
		}
		r.Status, r.FinishedAt = store.StatusSucceeded, &fin
		if err := st.FinishRun(t.Context(), &r); err != nil {
			t.Fatal(err)
		}
	}
	commands := [][]string{{"show"}, {"calls"}, {"calls", "-prompts"}, {"calls", "-hooks"}, {"handoff"}, {"experiments"}, {"findings", "-run"}}
	for _, me := range []string{"", "secret-1"} {
		t.Setenv("MOLA_RUN_ID", me)
		for _, c := range commands {
			b.ok(append(c, "secret-1")...)
		}
		contains(t, b.ok("runs"), "secret-1", "worker-1")
	}
	t.Setenv("MOLA_RUN_ID", "worker-1")
	for _, c := range commands {
		b.fails("not found", append(c, "secret")...)
		b.ok(append(c, "worker-1")...)
	}
	if out := b.ok("runs", "-n", "1"); strings.Contains(out, "secret-1") || !strings.Contains(out, "worker-1") {
		t.Error(out)
	}
	if out := b.ok("runs"); strings.Contains(out, "secret-1") {
		t.Error(out)
	}
	b.fails("mola purge is for the operator", "purge", "-prompts", "-yes")
}

// Event IDs and errors can quote text that someone else wrote.
func TestNoTerminalEscapesFromEventsAndErrors(t *testing.T) {
	b := newPlans(t)
	b.write("flows/manual.yaml", "steps:\n  s: {shell: 'true'}\n")
	b.ok("run", "manual", "-id", "x\x1b[31m")
	if out := b.ok("runs"); strings.ContainsRune(out, '\x1b') || !strings.Contains(out, "x?[31m") {
		t.Errorf("%q", out)
	}
	b.write("flows/bad\x1b[31m.yaml", "nonsense: true\n")
	cmd := exec.Command(os.Args[0], "-C", b.dir, "validate")
	out, err := cmd.CombinedOutput()
	if err == nil || strings.ContainsRune(string(out), '\x1b') || !strings.HasPrefix(string(out), "mola: ") || !strings.Contains(string(out), "bad?[31m") {
		t.Errorf("%q %v", out, err)
	}
}
