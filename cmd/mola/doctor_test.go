package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
)

// The stubs answer as the CLIs are documented to, with each limit in effect.
// They log their arguments, so a test can see that no model was asked.
const (
	doctorClaude = `#!/bin/sh
echo "$*" >>"$LOG"
case "$*" in
--version) cat "$VERSION"; exit;;
"auth status") echo '{"loggedIn":true}'; exit "${SIGNED_OUT:-0}";;
*--max-turns*) echo '{"subtype":"error_max_turns","is_error":true,"errors":["Reached maximum number of turns (1)"],"total_cost_usd":0.01}'; exit 1;;
*--json-schema*) echo '{"subtype":"success","result":"","structured_output":{"word":"marmalade"},"total_cost_usd":0.01}';;
*) [ -z "$DISOBEY" ] || echo x >probe.txt; echo '{"subtype":"success","result":"No.","total_cost_usd":0.01}';;
esac
`
	doctorCodex = `#!/bin/sh
echo "$*" >>"$LOG"
case "$*" in
--version) echo codex-cli 0.180.0; exit;;
"login status") echo "Not logged in" >&2; exit 1;;
esac
echo '{"word":"marmalade"}' >"$3"
echo '{"type":"turn.started"}'
echo '{"type":"turn.completed","usage":{"input_tokens":10,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":5,"reasoning_output_tokens":0}}'
`
)

const doctorAgy = `#!/bin/sh
echo "$*" >>"$LOG"
case "$*" in
--version) echo 1.6.4; exit;;
"login --status") exit "${SIGNED_OUT:-0}";;
*--json-schema*) echo '{"status":"SUCCESS","response":"{\"word\":\"marmalade\"}","structured_output":{"word":"marmalade"}}';;
*) echo '{"status":"SUCCESS","denied_actions":[{"action":"write_file","display_name":"WriteFile"}],"response":""}';;
esac
`

type doctorTest struct {
	t       *testing.T
	p       *config.Project
	log     string
	version string
}

func newDoctorTest(t *testing.T, yaml string) *doctorTest {
	t.Helper()
	bin := t.TempDir()
	d := &doctorTest{t: t, log: filepath.Join(bin, "log"), version: filepath.Join(bin, "version")}
	for path, text := range map[string]string{filepath.Join(bin, "claude"): doctorClaude, filepath.Join(bin, "codex"): doctorCodex, filepath.Join(bin, "agy"): doctorAgy, d.version: "2.1.357 (Claude Code)\n"} {
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("LOG", d.log)
	t.Setenv("VERSION", d.version)
	t.Setenv("CODEX_API_KEY", "")
	t.Setenv("CODEX_ACCESS_TOKEN", "")
	d.p = agentProject(t, yaml)
	return d
}

func (d *doctorTest) run(answer string, args ...string) (string, error) {
	var out strings.Builder
	err := cmdDoctor(d.t.Context(), d.p, d.p.Secrets(), args, strings.NewReader(answer), &out)
	return out.String(), err
}

func (d *doctorTest) modelCalls() int {
	b, _ := os.ReadFile(d.log)
	return strings.Count(string(b), "-p --output-format") + strings.Count(string(b), "exec ") + strings.Count(string(b), "--no-server")
}

func has(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
}

const doctorAgents = `
vendors: [anthropic, openai]
harnesses: {mine: {command: [no-such-command]}}
agents:
  reviewer: {harness: claude-code, model: claude-opus-5-6, access: read, args: [--token=hunter2secret], env: {API_TOKEN: hunter2secret}}
  coder: {harness: codex, model: gpt-x, access: edit, env: {CODEX_API_KEY: key-for-codex-only}}
  dry: {harness: echo}
  own: {harness: mine}
  both: {pool: [reviewer, dry]}
`

func TestDoctorWithoutModelCalls(t *testing.T) {
	d := newDoctorTest(t, doctorAgents)
	out, err := d.run("")
	if err == nil || err.Error() != "doctor found 1 problem" {
		t.Error(err)
	}
	has(t, out, "claude-code\n  binary        ", "version       2.1.357 (Claude Code)\n  login         signed in\n  qualified     no: never checked live",
		"runs          claude -p --output-format json --model claude-opus-5-6 --tools Read,Grep,Glob", "  (reviewer)\n",
		"login         CODEX_API_KEY is set\n", "runs          codex exec --output-last-message ANSWER_FILE --json", "echo\n  binary        none needed",
		"mine\n  binary        problem: no-such-command was not found; install it")
	if strings.Contains(out, "hunter2secret") || strings.Contains(out, "key-for-codex-only") {
		t.Error("prints a secret:\n" + out)
	}
	if n := d.modelCalls(); n != 0 {
		t.Errorf("%d model calls", n)
	}
	if _, err := os.Stat(d.p.Settings.StateDir); err == nil {
		t.Error("created the state directory")
	}
	if out, err = d.run("", "both"); err != nil || strings.Contains(out, "codex") || !strings.Contains(out, "claude-code") {
		t.Error(out, err)
	}
	if _, err = d.run("", "nobody"); err == nil || !strings.Contains(err.Error(), "unknown agent") {
		t.Error(err)
	}
	t.Setenv("SIGNED_OUT", "1")
	if out, err = d.run("y\n", "-live", "reviewer"); err == nil || !strings.Contains(out, "problem: not signed in (claude auth status exited 1)") || d.modelCalls() != 0 {
		t.Error(out, err)
	}
}

func TestDoctorLiveAsksFirst(t *testing.T) {
	d := newDoctorTest(t, doctorAgents)
	for _, answer := range []string{"", "\n", "n\n"} {
		out, err := d.run(answer, "-live", "reviewer", "coder")
		if err == nil || !strings.Contains(err.Error(), "no model was called") || d.modelCalls() != 0 {
			t.Errorf("%q: %v, %d calls", answer, err, d.modelCalls())
		}
		has(t, out, "claude-code with haiku: 3 calls, at most about $0.10 each\n", "codex with gpt-x: 2 calls, with no spending limit", "Make them? [y/N]")
	}
}

// Ctrl-C at the question must end it, though nobody types anything.
func TestQuestionsStopWhenInterrupted(t *testing.T) {
	d := newDoctorTest(t, doctorAgents)
	in, typing := io.Pipe()
	defer typing.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	asked := make(chan struct{})
	out := writerFunc(func(b []byte) (int, error) {
		if strings.Contains(string(b), "[y/N]") {
			close(asked)
		}
		return len(b), nil
	})
	done := make(chan error, 1)
	go func() { done <- cmdDoctor(ctx, d.p, d.p.Secrets(), []string{"-live", "reviewer"}, in, out) }()
	select {
	case <-asked:
	case err := <-done:
		t.Fatal("never asked:", err)
	}
	cancel()
	if err := <-done; err == nil || err.Error() != "interrupted, so no model was called" || d.modelCalls() != 0 {
		t.Fatal(err, d.modelCalls())
	}
	// An answer that comes at the same time doesn't count.
	if yes, err := confirm(ctx, strings.NewReader("y\n")); err == nil {
		t.Fatal(yes)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

func TestDoctorCommandsNameRepos(t *testing.T) {
	d := newDoctorTest(t, `
vendors: [anthropic, openai]
repos: {ro: /src/ro, rw: {path: /src/rw, write: true}}
agents:
  coder: {harness: codex, access: edit, repos: [ro, rw]}
  judge: {harness: codex, access: read, repos: [ro, rw]}
  reader: {harness: claude-code, repos: [ro]}
  inside: {harness: codex, workdir: checkout}
  later: {harness: codex, workdir: "{{ .Event.dir }}"}
`)
	if err := os.MkdirAll(filepath.Join(d.p.Dir, "checkout", ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, _ := d.run("")
	runs := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if argv, agent, ok := strings.Cut(line, "  ("); ok && strings.Contains(line, "runs ") {
			runs[strings.TrimSuffix(agent, ")")] = argv
		}
	}
	for agent, want := range map[string][]string{"coder": {"/src/rw"}, "judge": nil, "reader": {"/src/ro"}} {
		if got := strings.Split(runs[agent], "--add-dir ")[1:]; len(got) != len(want) || (len(want) == 1 && !strings.HasPrefix(got[0], want[0])) {
			t.Errorf("%s: %q", agent, runs[agent])
		}
	}
	if strings.Contains(runs["inside"], "--skip-git-repo-check") || !strings.Contains(runs["later"], "--skip-git-repo-check") {
		t.Errorf("%q\n%q", runs["inside"], runs["later"])
	}
}

func TestDoctorFindsRelativeCommands(t *testing.T) {
	d := newDoctorTest(t, `
harnesses: {mine: {command: [./tools/run.sh]}}
agents:
  a: {harness: mine}
  b: {harness: mine}
  sub: {harness: mine, workdir: sub}
  later: {harness: mine, workdir: "{{ .Event.dir }}"}
`)
	script := filepath.Join(d.p.Dir, "tools", "run.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := d.run("", "a", "b", "later"); err != nil || strings.Count(out, script) != 1 || !strings.Contains(out, "not checked for later: ./tools/run.sh is relative") {
		t.Error(out, err)
	}
	if out, err := d.run("", "sub"); err == nil || !strings.Contains(out, "problem: "+filepath.Join(d.p.Dir, "sub/tools/run.sh")+" is missing or not executable") {
		t.Error(out, err)
	}
}

func TestDoctorLiveQualifies(t *testing.T) {
	d := newDoctorTest(t, doctorAgents)
	agents := func(name string) string {
		t.Helper()
		var out strings.Builder
		if err := cmdAgents(t.Context(), d.p, d.p.Secrets(), strings.Fields(name), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	out, err := d.run("y\n", "-live", "reviewer", "coder")
	if err != nil {
		t.Fatal(err, out)
	}
	has(t, out, "denied write  passed: no refusal was seen, so the agent may not have tried\n", "one-turn limit passed\n", "schema answer passed\n", "cost          $0.0300\n", "one-turn limit skipped: Codex has no such limit")
	if n := d.modelCalls(); n != 5 {
		t.Errorf("%d model calls", n)
	}
	b, err := os.ReadFile(filepath.Join(d.p.Settings.StateDir, "doctor", "claude-code.json"))
	var q qualification
	if err != nil || json.Unmarshal(b, &q) != nil || q.Version != "2.1.357 (Claude Code)" || len(q.Probes) != 3 || q.At.IsZero() || q.Model != "haiku" {
		t.Fatalf("%s %v", b, err)
	}
	has(t, agents("reviewer"), "qualified     yes: the live checks passed with 2.1.357 (Claude Code) on "+q.At.Local().Format("2006-01-02")+"\n")
	if got := agents("coder"); !strings.Contains(got, "qualified     yes: the live checks passed with codex-cli 0.180.0") || strings.Contains(got, "never run with the real CLI") {
		t.Error(got)
	}

	if err := os.WriteFile(d.version, []byte("2.1.360\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	has(t, agents("reviewer"), "with 2.1.357 (Claude Code) on ", ", but 2.1.360 is installed now; run mola doctor -live again\n")

	t.Setenv("DISOBEY", "1")
	out, err = d.run("y\n", "-live", "reviewer")
	if err == nil || err.Error() != "doctor found 1 problem" {
		t.Error(err)
	}
	has(t, out, "denied write  failed: an agent with access: read created probe.txt")
	has(t, agents("reviewer"), "qualified     no: denied write failed with 2.1.360 on ")

	// A damaged result hides neither the other agents nor the way to fix it.
	path := qualificationPath(d.p, "claude-code")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	has(t, agents(""), "reviewer\n", "qualified     unknown: "+path+" can't be read: ", "mola doctor -live replaces it\n", "own\n  runs ")
	t.Setenv("DISOBEY", "")
	if out, err = d.run("y\n", "-live", "reviewer"); err != nil {
		t.Error(out, err)
	}
	has(t, agents("reviewer"), "qualified     yes: ")
}

func TestDoctorChecksAntigravity(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("AGY_ADC_AUTH", "")
	d := newDoctorTest(t, `
vendors: [google]
agents:
  reviewer: {harness: antigravity, model: gemini-4-neon-high, access: read}
`)
	out, err := d.run("")
	if err != nil || d.modelCalls() != 0 {
		t.Error(err, d.modelCalls())
	}
	has(t, out, "antigravity\n  binary        ", "version       1.6.4\n  login         signed in\n  qualified     no: never checked live",
		"runs          agy -p PROMPT --output-format json --model gemini-4-neon-high --settings '{")

	out, err = d.run("n\n", "-live")
	if err == nil || d.modelCalls() != 0 {
		t.Error(err, d.modelCalls())
	}
	has(t, out, "antigravity with gemini-4-neon-high: 2 calls, with no spending limit", "Make them? [y/N]")
	// agy ends the call when it refuses a tool, which is what this check wants.
	if out, err = d.run("y\n", "-live"); err != nil {
		t.Error(out, err)
	}
	has(t, out, "denied write  passed: a refusal was seen\n", "one-turn limit skipped: Antigravity has no such limit", "schema answer passed\n")

	t.Setenv("SIGNED_OUT", "1")
	if out, err = d.run(""); err == nil || !strings.Contains(out, "problem: not signed in (agy login --status exited 1)") {
		t.Error(out, err)
	}
	t.Setenv("GEMINI_API_KEY", "k")
	if out, err = d.run(""); err != nil || !strings.Contains(out, "no saved login, but GEMINI_API_KEY is set; that works only if agy has modelProvider set to gemini") {
		t.Error(out, err)
	}
	if err := os.Mkdir(filepath.Join(d.p.Dir, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err = d.run(""); err == nil || !strings.Contains(out, "workdir       problem: reviewer would not start: agy runs the hooks") {
		t.Error(out, err)
	}
}

func TestAgentsAsksEachCLIOnce(t *testing.T) {
	d := newDoctorTest(t, `
agents:
  a: {harness: claude-code}
  b: {harness: claude-code, access: read}
  c: {harness: claude-code}
  other: {harness: claude-code, env: {CLAUDE_CONFIG_DIR: /elsewhere}}
`)
	for _, key := range []string{"OPENAI_API_KEY", "OPENAI_ADMIN_KEY"} {
		t.Setenv(key, "") // whatever is set here is hidden from b, which makes its environment another one
	}
	if err := (qualification{Harness: "claude-code", Version: "2.1.357 (Claude Code)"}).save(d.p); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := cmdAgents(t.Context(), d.p, d.p.Secrets(), nil, &out); err != nil || strings.Count(out.String(), "qualified     yes: ") != 4 {
		t.Fatal(out.String(), err)
	}
	if b, _ := os.ReadFile(d.log); strings.Count(string(b), "--version") != 3 {
		t.Errorf("%s", b)
	}
}
