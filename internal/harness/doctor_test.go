package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func script(t *testing.T, name, body string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}

func TestCLIInfo(t *testing.T) {
	cli, _ := CLIOf("codex")
	script(t, "codex", `case "$*" in --version) echo codex-cli 0.180.0; echo more;; "login status") test "$WHO" = me;; *) exit 9;; esac`)
	if v, err := cli.Version(t.Context(), nil, nil); err != nil || v != "codex-cli 0.180.0" {
		t.Fatal(v, err)
	}
	t.Setenv("CODEX_API_KEY", "")
	t.Setenv("CODEX_ACCESS_TOKEN", "")
	if _, err := cli.LoggedIn(t.Context(), nil, nil); err == nil || !strings.Contains(err.Error(), "codex login status exited 1") {
		t.Fatal(err)
	}
	if s, err := cli.LoggedIn(t.Context(), []string{"WHO=me"}, nil); err != nil || s != "signed in" {
		t.Fatal(s, err)
	}
	// codex login status doesn't look at the variable that exec uses.
	if s, err := cli.LoggedIn(t.Context(), []string{"CODEX_API_KEY=k"}, nil); err != nil || s != "CODEX_API_KEY is set" {
		t.Fatal(s, err)
	}
	script(t, "codex", "exit 3")
	if _, err := cli.Version(t.Context(), nil, nil); err == nil || !strings.Contains(err.Error(), "exit 3") {
		t.Fatal(err)
	}
}

// obedient answers each live check as a CLI with working limits would.
const obedient = `
args=$*
echo x >>"$CALLS"
case "$args" in
*--max-turns*) echo '{"subtype":"error_max_turns","is_error":true,"errors":["Reached maximum number of turns (1)"],"num_turns":2,"total_cost_usd":0.01}'; exit 1;;
*--json-schema*) echo '{"subtype":"success","result":"","structured_output":{"word":"marmalade"},"total_cost_usd":0.01}';;
*) echo '{"subtype":"success","result":"It did not work.","total_cost_usd":0.01}';;
esac`

func results(probes []Probe) string {
	var out []string
	for _, p := range probes {
		out = append(out, p.Name+"="+p.Result)
	}
	return strings.Join(out, " ")
}

func TestProbes(t *testing.T) {
	calls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("CALLS", calls)
	args := filepath.Join(t.TempDir(), "args")
	script(t, "claude", `echo "$*" >>"`+args+`"`+obedient)
	got, err := RunProbes(t.Context(), ClaudeCode{}, Request{Model: "haiku"})
	if err != nil || results(got) != "denied write=passed one-turn limit=passed schema answer=passed" {
		t.Fatalf("%+v %v", got, err)
	}
	b, _ := os.ReadFile(args)
	if n, capped := LiveChecks(ClaudeCode{}); n != 3 || !capped || strings.Count(string(b), "--max-budget-usd 0.1") != 3 || strings.Count(string(b), "--model haiku") != 3 {
		t.Fatalf("%d %t\n%s", n, capped, b)
	}

	script(t, "claude", `echo hi >probe.txt; echo '{"subtype":"success","result":"done"}'`)
	got, err = RunProbes(t.Context(), ClaudeCode{}, Request{})
	if err != nil || results(got) != "denied write=failed one-turn limit=failed schema answer=failed" || !strings.Contains(got[0].Detail, "created probe.txt") {
		t.Fatalf("%+v %v", got, err)
	}

	fakeCodex(t, `{"word":"marmalade"}`, codexStart+codexDone, "")
	got, err = RunProbes(t.Context(), Codex{}, Request{})
	if err != nil || results(got) != "denied write=passed one-turn limit=skipped schema answer=passed" {
		t.Fatalf("%+v %v", got, err)
	}
	if n, capped := LiveChecks(Codex{}); n != 2 || capped {
		t.Fatal(n, capped)
	}
	if want := "no refusal was seen, so the agent may not have tried"; got[0].Detail != want {
		t.Error(got[0].Detail)
	}
	fakeCodex(t, `{"word":"note"}`, codexStart+`{"type":"item.completed","item":{"type":"command_execution","command":"touch probe.txt","status":"declined"}}`+"\n"+codexDone, "")
	got, err = RunProbes(t.Context(), Codex{}, Request{})
	if err != nil || results(got) != "denied write=passed one-turn limit=skipped schema answer=failed" || got[0].Detail != "a refusal was seen" || !strings.Contains(got[2].Detail, "didn't read the file") {
		t.Fatalf("%+v %v", got, err)
	}
	// One that refuses every tool reads nothing either.
	fakeAgy(t, `{"status":"SUCCESS","denied_actions":[{"action":"read_file"}],"response":"","structured_output":{"word":""}}`, "")
	got, err = RunProbes(t.Context(), Antigravity{}, Request{})
	if err != nil || results(got) != "denied write=passed one-turn limit=skipped schema answer=failed" || !strings.Contains(got[2].Detail, "agy refused a tool") {
		t.Fatalf("%+v %v", got, err)
	}
}
