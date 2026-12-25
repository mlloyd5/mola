package harness

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeCodex puts a codex on PATH that writes answer to the file it is given,
// prints events in the format of `codex exec --json`, and runs script. The
// script starts in the workdir with $answer set.
func fakeCodex(t *testing.T, answer, events, script string) {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{"events": events, "answer": answer} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	body := "#!/bin/sh\nfor a in \"$@\"; do printf '<%s>' \"$a\"; done >\"" + dir + "/args\"\nanswer=$3\ncat >/dev/null\n" +
		"[ -s '" + dir + "/answer' ] && cat '" + dir + "/answer' >\"$answer\"\ncat '" + dir + "/events'\n" + script + "\n"
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("CODEX_ARGS", filepath.Join(dir, "args"))
}

// The events are those of Codex 0.180: exec_events.rs in its source.
const (
	codexStart = `{"type":"thread.started","thread_id":"0199-t1"}
{"type":"turn.started"}
`
	codexWork = `{"type":"item.started","item":{"id":"item_0","type":"command_execution","command":"bash -lc ls","aggregated_output":"","exit_code":null,"status":"in_progress"}}
{"type":"item.completed","item":{"id":"item_0","type":"command_execution","command":"bash -lc ls","aggregated_output":"docs\n","exit_code":0,"status":"completed"}}
{"type":"item.completed","item":{"id":"item_1","type":"error","message":"model rerouted: a -> b","severity":"warning"}}
{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":"done"}}
`
	codexDone = `{"type":"turn.completed","usage":{"input_tokens":1000,"cached_input_tokens":600,"cache_write_input_tokens":100,"output_tokens":50,"reasoning_output_tokens":20}}
`
	codexRetry = `{"type":"error","message":"Reconnecting... 1/5 (unexpected status 429 Too Many Requests)"}
`
	codexTimeout = `{"type":"item.completed","item":{"id":"item_9","type":"error","message":"Timed out waiting for the next goal turn to start.","severity":"warning"}}
`
)

func TestCodexOutcomes(t *testing.T) {
	const untrusted = "echo 'warning: Untrusted project-local configuration is disabled.' >&2; exit 1"
	failed := func(message string) string {
		return codexStart + `{"type":"turn.failed","error":{"message":"` + message + `"}}` + "\n"
	}
	for _, c := range []struct {
		name, answer, events, script string
		want                         Outcome
		err                          string // "" means the call succeeded
	}{
		{"ok", "done", codexStart + codexWork + codexDone, "", OK, ""},
		{"retried error", "done", codexStart + codexRetry + codexDone, "", OK, ""},
		{"unknown events", "done", `{"type":"later","usage":"x","error":3,"item":[1]}` + "\n" + codexStart + codexDone, "", OK, ""},
		{"warning on stderr", "done", codexStart + codexDone, "echo careful >&2", OK, ""},
		{"turn failed", "", failed("the model said no"), "exit 1", Failed, "codex reported an error: the model said no"},
		{"usage limit", "", failed("You’ve hit your usage limit. Try again later."), "exit 1", RateLimited, "wait before running it again"},
		{"429", "", failed("exceeded retry limit, last status: 429 Too Many Requests"), "exit 1", RateLimited, "429"},
		{"401", "", failed("unexpected status 401 Unauthorized: no"), "exit 1", Auth, "run codex login"},
		{"signed out", "", "", "echo 'Not logged in. Run `codex login` or set CODEX_API_KEY.' >&2; exit 1", Auth, "exited 1: Not logged in"},
		{"bad argument", "", "", "echo \"error: unexpected argument '--x' found\" >&2; exit 2", Failed, "exited 2: error: unexpected argument"},
		{"unretried error", "", `{"type":"error","message":"no such model"}` + "\n", "exit 1", Failed, "exited 1: no such model"},
		// An interrupted turn has no event of its own.
		{"interrupted", "", codexStart + codexWork, "exit 1", Incomplete, "it ended before its turn did (exit 1)"},
		{"turn without an end", "", codexStart, "", Incomplete, "ended before its turn did"},
		{"cut off", "", codexStart + codexRetry, "exit 1", Incomplete, "(exit 1): Reconnecting"},
		{"lost its server", "", codexStart + codexRetry, "echo 'Error: app-server disconnected: broken pipe' >&2; exit 1", Incomplete,
			"Too Many Requests); Error: app-server disconnected: broken pipe"},
		{"stderr about something else", "", `{"type":"error","message":"unexpected status 401 Unauthorized"}` + "\n", untrusted, Auth, "exited 1: unexpected status 401 Unauthorized; warning: Untrusted"},
		{"cut off, stderr about something else", "", codexStart + codexRetry, untrusted, Incomplete, "(exit 1): Reconnecting"},
		{"no next turn, stderr about something else", "done", codexStart + codexDone + codexTimeout, untrusted, Failed, "exited 1: Timed out waiting"},
		{"killed", "", codexStart, "kill -9 $$", Incomplete, "it ended before its turn did (exit -1)"},
		{"second turn cut off", "done", codexStart + codexDone + `{"type":"turn.started"}`, "", Incomplete, "ended before its turn did"},
		{"no events", "done", "", "", Incomplete, "ended before its turn did"},
		{"no answer", "", codexStart + codexDone, "", Incomplete, "no final message"},
		{"blank answer", " \n", codexStart + codexDone, "", Incomplete, "no final message"},
		{"exit after completing", "done", codexStart + codexDone, "exit 1", Failed, "exited 1"},
		// The 429 was over when the turn completed.
		{"exit after a retry", "done", codexStart + codexRetry + codexDone, "exit 1", Failed, "exited 1"},
		{"no next turn", "done", codexStart + codexRetry + codexDone + codexTimeout, "exit 1", Failed, "exited 1: Timed out waiting"},
		{"not JSON", "done", codexStart + "Segmentation fault\n", "exit 1", Failed, "exited 1, and its JSON output could not be read"},
		{"not JSON, but fine", "done", codexStart + "hello\n", "", Failed, "its JSON output could not be read"},
		{"not JSON, signed out", "", "Warning: x\n", "echo 'Not logged in' >&2; exit 1", Auth, "exited 1: Not logged in"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeCodex(t, c.answer, c.events, c.script)
			r, err := (Codex{}).Run(t.Context(), Request{Workdir: t.TempDir()})
			if r.Outcome != c.want || (r.Outcome == OK) != (r.Detail == "") {
				t.Errorf("got %q %q", r.Outcome, r.Detail)
			}
			if (err == nil) != (c.err == "") || (err != nil && !strings.Contains(err.Error(), c.err)) {
				t.Errorf("error: %v", err)
			}
		})
	}
}

func TestCodexUsageAndCost(t *testing.T) {
	price := &Price{In: 2, Out: 10, CacheRead: 0.5, CacheWrite: 4}
	run := func(events string, price *Price) Result {
		t.Helper()
		fakeCodex(t, "done", events, "")
		r, _ := (Codex{}).Run(t.Context(), Request{Workdir: t.TempDir(), Price: price})
		return r
	}
	r := run(codexStart+codexDone, nil)
	if r.InputTokens != 400 || r.CacheReadTokens != 600 || r.OutputTokens != 50 || r.SessionID != "0199-t1" {
		t.Errorf("%+v", r)
	}
	if r.CostKnown || r.CostEstimated || r.CostUSD != 0 {
		t.Errorf("a cost without a price: %+v", r)
	}
	// 300 plain, 600 read, 100 written and 50 output tokens, each charged once.
	const once = (300*2 + 600*0.5 + 100*4 + 50*10) / 1e6
	near := func(got, want float64) bool { return math.Abs(got-want) < 1e-12 }
	if r = run(codexStart+codexDone, price); !r.CostKnown || !r.CostEstimated || !near(r.CostUSD, once) {
		t.Errorf("%+v", r)
	}
	// Following a goal starts more turns, and each reports only its own usage.
	if r = run(codexStart+codexDone+`{"type":"turn.started"}`+"\n"+codexDone, price); !r.CostKnown || !near(r.CostUSD, 2*once) || r.OutputTokens != 100 {
		t.Errorf("%+v", r)
	}
	// What a failed turn used isn't reported, so the total isn't known.
	r = run(codexStart+codexDone+`{"type":"turn.started"}`+"\n"+`{"type":"turn.failed","error":{"message":"x"}}`, price)
	if r.CostKnown || !r.CostEstimated || !near(r.CostUSD, once) {
		t.Errorf("%+v", r)
	}
	// Nor is it if Mola couldn't read what came after a turn.
	if r = run(codexStart+codexDone+"oops\n"+codexDone, price); r.CostKnown || !r.CostEstimated || !near(r.CostUSD, once) {
		t.Errorf("%+v", r)
	}
	if r = run(codexStart+`{"type":"turn.completed"}`, price); r.CostKnown || r.CostEstimated {
		t.Errorf("%+v", r)
	}
}

func TestCodexKeepsUsageOfAStoppedCall(t *testing.T) {
	printed := filepath.Join(t.TempDir(), "printed")
	fakeCodex(t, "", codexStart+codexDone+`{"type":"turn.started"}`+"\n", "touch '"+printed+"'; exec sleep 60")
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	go func() {
		// However long the stand-in takes to start, stop it only afterwards.
		for ctx.Err() == nil {
			if _, err := os.Stat(printed); err == nil {
				cancel(errors.New("stopped by the test"))
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	r, err := (Codex{}).Run(ctx, Request{Workdir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "codex: stopped by the test") || r.SessionID != "0199-t1" || r.OutputTokens != 50 {
		t.Fatalf("%+v: %v", r, err)
	}
}

func TestCodexSchema(t *testing.T) {
	schema := `{"type":"object"}`
	script := `while [ $# -gt 0 ]; do [ "$1" = --output-schema ] && cat "$2" >schema.txt; shift; done`
	fakeCodex(t, "{\"ok\":true}\n", codexStart+codexDone, script)
	dir := t.TempDir()
	r, err := (Codex{}).Run(t.Context(), Request{Workdir: dir, Schema: []byte(schema)})
	if err != nil || string(r.Structured) != `{"ok":true}` {
		t.Fatalf("%+v: %v", r, err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "schema.txt")); string(got) != schema {
		t.Errorf("schema file: %q", got)
	}
	fakeCodex(t, "I can't", codexStart+codexDone, "")
	if r, err = (Codex{}).Run(t.Context(), Request{Workdir: dir, Schema: []byte(schema)}); err == nil || r.Outcome != Incomplete || r.Structured != nil {
		t.Fatalf("%+v: %v", r, err)
	}
}

func TestCodexDenials(t *testing.T) {
	event := `{"type":"item.completed","item":{"id":"i","type":"command_execution","command":"rm -rf hunter2","aggregated_output":"","exit_code":null,"status":"declined"}}` + "\n"
	fakeCodex(t, "done", codexStart+event+codexDone, "")
	r, err := (Codex{}).Run(t.Context(), Request{Workdir: t.TempDir(), Redact: func(s string) string { return strings.ReplaceAll(s, "hunter2", "[X]") }})
	if err != nil || !slices.Equal(r.Denials, []string{"command: rm -rf [X]"}) {
		t.Fatalf("%+v: %v", r, err)
	}
}

const codexPrivacy = `<-c><analytics.enabled=false><-c><feedback.enabled=false><-c><otel.exporter="none"><-c><otel.trace_exporter="none"><-c><otel.metrics_exporter="none"><-c><check_for_update_on_startup=false><->`

func TestCodexCommandLine(t *testing.T) {
	repo, plain := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(repo, "a", "b")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(plain, "link") // Codex sees where it leads
	if err := os.Symlink(sub, link); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		req  Request
		want string // between --json and the privacy settings
	}{
		{"no limits", Request{Workdir: sub, Model: "m", Args: []string{"--x"}}, "<--model><m><--x>"},
		{"through a link", Request{Workdir: link}, ""},
		{"outside Git", Request{Workdir: plain}, "<--skip-git-repo-check>"},
		// Codex refuses a switch that it gets twice.
		{"own switches", Request{Workdir: plain, Args: []string{"--skip-git-repo-check", "--ephemeral"}, Policy: Policy{Access: AccessEdit}},
			`<--sandbox><workspace-write><-c><approval_policy="never"><-c><web_search="disabled"><--skip-git-repo-check><--ephemeral>`},
		{"writable repos only", Request{Workdir: repo, Dirs: []string{"/a", "/b"}, WriteDirs: []string{"/b"}, Policy: Policy{Effort: "high"}},
			`<-c><model_reasoning_effort="high"><--add-dir></b>`},
	} {
		fakeCodex(t, "done", codexStart+codexDone, "")
		if _, err := (Codex{}).Run(t.Context(), c.req); err != nil {
			t.Fatal(c.name, err)
		}
		b, _ := os.ReadFile(os.Getenv("CODEX_ARGS"))
		start, rest, _ := strings.Cut(string(b), "<--json>")
		if !strings.HasPrefix(start, "<exec><--output-last-message></") || rest != c.want+codexPrivacy {
			t.Errorf("%s: %s", c.name, b)
		}
	}
	fakeCodex(t, "done", codexStart+codexDone, "")
	if _, err := (Codex{}).Run(t.Context(), Request{Workdir: repo, Args: []string{"--experimental-json"}}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(os.Getenv("CODEX_ARGS")); strings.Contains(string(b), "<--json>") {
		t.Error("two spellings of --json:", string(b))
	}
}

func TestCodexHidesOtherKeys(t *testing.T) {
	fakeCodex(t, "", codexStart+codexDone, `printf '%s %s' "${ANTHROPIC_API_KEY-unset}" "${CODEX_API_KEY-unset}" >"$answer"`)
	t.Setenv("ANTHROPIC_API_KEY", "k")
	t.Setenv("CODEX_API_KEY", "own")
	r, err := (Codex{}).Run(t.Context(), Request{Workdir: t.TempDir(), Unset: []string{"ANTHROPIC_API_KEY"}})
	if err != nil || r.Text != "unset own" {
		t.Fatalf("%+v: %v", r, err)
	}
}

func TestCodexFlags(t *testing.T) {
	isolated := []string{"--ignore-user-config", "--ignore-rules", "-c", "features.hooks=false", "-c", "features.apps=false",
		"-c", "skills.include_instructions=false", "-c", "project_doc_max_bytes=0"}
	sandboxed := func(mode string) []string {
		return []string{"--ephemeral", "--sandbox", mode, "-c", `approval_policy="never"`, "-c", `web_search="disabled"`}
	}
	for _, c := range []struct {
		name string
		p    Policy
		want []string
	}{
		{"nothing set", Policy{}, nil},
		{"full", Policy{Access: AccessFull}, nil},
		{"read", Policy{Access: AccessRead, Isolate: true}, append(sandboxed("read-only"), isolated...)},
		{"read with settings", Policy{Access: AccessRead}, sandboxed("read-only")},
		{"edit", Policy{Access: AccessEdit}, sandboxed("workspace-write")},
		{"isolate", Policy{Isolate: true}, isolated},
		{"effort", Policy{Effort: "xhigh"}, []string{"-c", `model_reasoning_effort="xhigh"`}},
	} {
		if got := (Codex{}).Flags(c.p); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}

func TestCodexConflicts(t *testing.T) {
	read, edit, full := Policy{Access: AccessRead, Isolate: true}, Policy{Access: AccessEdit}, Policy{Access: AccessFull, Effort: "low"}
	for _, c := range []struct {
		p    Policy
		args string
		want string // "" is fine
	}{
		{Policy{}, "--yolo --cd /x -c approval_policy=never", ""},
		{read, "-c model_verbosity=low --color never", ""},
		{read, "--sandbox danger-full-access", "use access"},
		{read, "--sandbox=danger-full-access", "--sandbox in args"},
		{read, "-s workspace-write", "use access"},
		{read, "-sworkspace-write", "use access"},
		{read, "--yolo", "use access"},
		{read, "--dangerously-bypass-approvals-and-sandbox", "use access"},
		{read, "--not-so-yolo", "use access"},
		{read, "-c approval_policy=on-request", "-c approval_policy in args"},
		{read, "--config approval_policy=on-request", "use access"},
		{read, "--config=sandbox_mode=x", "use access"},
		{read, "-csandbox_mode=x", "use access"},
		{read, "-c permissions.mine.extends=x", "use access"},
		{read, "-c web_search=live", "use access"},
		{read, "-C /elsewhere", "use workdir"},
		{read, "--cloud", "use access"},
		{read, "--trust", "use isolate"},
		{read, "-p ci", "use isolate"},
		{read, "-c projects./x.trust_level=trusted", "use isolate"},
		{read, "--enable hooks", "use isolate"},
		{edit, "-p ci --enable hooks -c web_search=live -c sandbox_workspace_write.network_access=true", ""},
		{edit, "-c sandbox_workspace_write.writable_roots=[\"/x\"]", "use repos"},
		// A table replaces the one that Mola's own settings are in.
		{read, "-c features={hooks=true}", "-c features in args replaces that whole table"},
		{read, "-c skills={include_instructions=true}", "-c skills.NAME=VALUE"},
		{read, "-c features.connectors=true", "use isolate"},
		{read, "--enable connectors", "use isolate"},
		{edit, "-c sandbox_workspace_write={writable_roots=[\"/x\"]}", "replaces that whole table"},
		{edit, "-c features={web_search=true} -c skills={}", ""},
		{full, "-c sandbox_workspace_write={writable_roots=[\"/x\"]}", ""},
		{edit, "--add-dir /x", "use repos"},
		{edit, "--worktree", "use workdir"},
		{full, "--yolo --add-dir /x", ""},
		{full, "--effort high", "use effort"},
		{full, "-c model_reasoning_effort=high", "use effort"},
	} {
		err := (Codex{}).Conflict(c.p, strings.Fields(c.args), nil)
		if (err == nil) != (c.want == "") || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%+v %s: %v", c.p, c.args, err)
		}
	}
}

func TestCodexGaps(t *testing.T) {
	args := strings.Fields("-c sandbox_workspace_write.network_access=true -p ci --search x -c mcp_servers.x.url=y --color never")
	got := strings.Join((Codex{}).Gaps(Policy{Access: AccessEdit}, args), "\n")
	for _, want := range []string{"-c sandbox_workspace_write.network_access, --profile, -c mcp_servers.x.url in args can allow more", "hooks and MCP servers can run outside", "can't commit"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if got := (Codex{}).Gaps(Policy{}, args); got != nil {
		t.Error(got)
	}
}
