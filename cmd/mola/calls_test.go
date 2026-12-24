package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	runs, err := st.ListRuns(t.Context(), "f", 1)
	if err != nil || len(runs) != 1 {
		t.Fatal(runs, err)
	}
	if err := run([]string{"-C", dir, "show", runs[0].ID}); err != nil {
		t.Fatal(err)
	}
	return st, runs[0].ID
}

func TestCallsAndPurge(t *testing.T) {
	st, id := callProject(t)
	ctx := t.Context()
	calls, err := st.Invocations(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	showCalls(calls[2:], "", &out)
	if got := out.String(); !strings.HasPrefix(got, "call: c · limit_turns · 1 turn · 1 tool call refused · session s1  [") || !strings.HasSuffix(got, "      Reached the maximum\n") {
		t.Errorf("show: %s", got)
	}
	out.Reset()
	showCalls([]store.Invocation{{Outcome: "from_a_newer_mola", Detail: "why"}}, "step x: why", &out)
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
