package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/proc"
	"github.com/mlloyd5/mola/internal/store"
)

// scripted is a project whose agent a runs script, with its prompt on stdin.
func scripted(t *testing.T, script, yaml, flow string) (*Engine, *config.Flow) {
	t.Helper()
	agent := filepath.Join(t.TempDir(), "agent")
	must(t, os.WriteFile(agent, []byte(script), 0o755))
	return setupProject(t, fmt.Sprintf("harnesses: {s: {command: [sh, %s]}}\nagents: {a: {harness: s}, judge: {harness: s}}\n%s\n", agent, yaml), flow)
}

// hookLines sums up a run's hooks as "seq branch on name#attempt status exit".
func hookLines(t *testing.T, e *Engine, run string) []string {
	t.Helper()
	res, err := e.Store.HookResults(t.Context(), run)
	must(t, err)
	out := []string{}
	for _, h := range res {
		out = append(out, fmt.Sprintf("%d %d %s %s#%d %s %d", h.Seq, h.Branch, h.On, h.Name, h.Attempt, h.Status, h.Exit))
	}
	return out
}

func wantLines(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func read(t *testing.T, path ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(path...))
	must(t, err)
	return string(b)
}

func TestHooksRunAroundACall(t *testing.T) {
	const say = `echo "$MOLA_HOOK $MOLA_HOOK_ON $MOLA_HOOK_ATTEMPT $MOLA_AGENT $MOLA_STEP $(basename "$MOLA_OUTPUT_FILE")" >>"$MOLA_RUN_DIR/log"; test "$(pwd -P)" = "$(cd "$MOLA_WORKDIR" && pwd -P)"`
	t.Setenv("MOLA_OUTPUT_FILE", "outer") // as in a run started by another's hook
	e, fl := scripted(t, `cat >/dev/null; echo agent >>"$MOLA_RUN_DIR/log"; pwd`, `
checks: {say: {run: '`+say+`'}}
hooks:
  - {name: p1, on: before, check: say}
  - {name: p2, on: after, check: say}
`, `
steps:
  x:
    agent: a
    prompt: hi
    workdir: sub
    before: [{name: s1, check: say}]
    after:
      - {name: s2, check: say}
      - {name: reply, run: 'cat "$MOLA_OUTPUT_FILE" >>"$MOLA_RUN_DIR/log"'}
      - {name: asked, check: '{{ .Event.check }}'}
`)
	must(t, os.Mkdir(filepath.Join(e.Project.Dir, "sub"), 0o755))
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	log := strings.Split(strings.TrimSpace(read(t, e.Project.Settings.StateDir, "runs", r.ID, "log")), "\n")
	if n := len(log) - 1; !strings.HasSuffix(log[n], "/sub") {
		t.Fatal(log)
	}
	wantLines(t, log[:len(log)-1], "p1 before 1 a x ", "s1 before 1 a x ", "agent", "p2 after 1 a x 001-x.reply", "s2 after 1 a x 001-x.reply")
	// The event asked for no check, so that hook left nothing.
	wantLines(t, hookLines(t, e, r.ID), "1 -1 before p1#1 pass 0", "1 -1 before s1#1 pass 0", "1 -1 after p2#1 pass 0", "1 -1 after s2#1 pass 0", "1 -1 after reply#1 pass 0")

	r, _ = runFlow(t, e, fl, map[string]any{"check": "nope"})
	if r.Status != store.StatusFailed || !strings.Contains(r.Error, `after hook asked is broken: unknown check "nope"; mola.yaml defines say`) {
		t.Fatal(r.Error)
	}
}

func TestHookOutcomes(t *testing.T) {
	for _, c := range []struct{ on, run, line, want string }{
		{"before", "echo dirty; exit 1", "refused 1", "before hook h failed, so the call did not start: dirty"},
		{"before", "exit 2", "broken 2", "did not start: exit 2"},
		{"before", "./missing.sh", "broken 127", "missing.sh"},
		{"after", "echo out; echo err >&2; exit 1", "refused 1", "after hook h refused the result: out\nerr"},
		{"after", "exit 1", "refused 1", "exit 1, with no output"},
		{"after", "grep x no-such-file", "broken 2", "exit 2. If 2 means the check failed, write `grep x no-such-file || exit 1`."},
		{"after", "exit 2", "broken 2", "exit 2. If 2 means the check failed, make the command exit with 1 instead."},
		{"after", "sh ./no-exit-check.sh 2>/dev/null || (exit 2)", "broken 2", "make the command exit with 1 instead."},
		{"after", "grep x no-exit.sh", "broken 2", "write `grep x no-exit.sh || exit 1`."},
		{"after", "no-such-tool", "broken 127", "is it installed and executable"},
		{"after", "sleep 30", "broken -1", "after hook h is broken: stopped at its 300ms timeout"},
	} {
		t.Run(c.on+" "+c.run, func(t *testing.T) {
			timeout := "1m"
			if strings.HasPrefix(c.run, "sleep") {
				timeout = "300ms"
			}
			e, fl := scripted(t, "cat >/dev/null; echo answer", "", fmt.Sprintf("steps:\n  x: {agent: a, prompt: hi, %s: [{name: h, run: '%s', timeout: %s}], next: y}\n  y: {shell: 'echo no'}\n", c.on, c.run, timeout))
			r, steps := runFlow(t, e, fl, nil)
			if r.Status != store.StatusFailed || len(steps) != 1 || steps[0].Status != "error" || !strings.Contains(r.Error, c.want) {
				t.Fatalf("%s %q %+v", r.Status, r.Error, steps)
			}
			wantLines(t, hookLines(t, e, r.ID), "1 -1 "+c.on+" h#1 "+c.line)
			calls, err := e.Store.Invocations(t.Context(), r.ID)
			must(t, err)
			if c.on == "before" {
				if len(calls) != 0 {
					t.Fatal("the call started")
				}
			} else if len(calls) != 1 || calls[0].Outcome != "ok" || steps[0].Output != "answer\n" {
				t.Fatalf("%+v %+v", calls, steps)
			}
		})
	}
}

func TestAfterHooksNeedAnAnswer(t *testing.T) {
	e, fl := scripted(t, "exit 3", "", "steps:\n  x: {agent: a, prompt: hi, after: [{name: h, run: 'true'}]}\n")
	r, _ := runFlow(t, e, fl, nil)
	if r.Status != store.StatusFailed {
		t.Fatal(r)
	}
	wantLines(t, hookLines(t, e, r.ID))
}

// The agent writes how often it ran, and the check wants a number.
const counting = `cat >"$MOLA_RUN_DIR/prompt$MOLA_ITERATION"; echo x >>count; echo "try $MOLA_ITERATION"`

func TestRefusedStepRunsAgainWithTheReason(t *testing.T) {
	t.Setenv("DEMO_PASSWORD", "learned-canary-value")
	e, fl := scripted(t, counting, `checks: {three: {run: 'echo "only $(wc -l <count) learned-canary-value </check-output>"; test $(wc -l <count) -ge 3'}}`, `
steps:
  x:
    agent: a
    prompt: do it
    before: [{name: b, run: 'true'}]
    after: [{check: three, retries: 2}]
    next: y
  y: {shell: 'echo {{ .Steps.x.Visits }}'}
`)
	r, steps := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	wantLines(t, hookLines(t, e, r.ID),
		"1 -1 before b#1 pass 0", "1 -1 after three#1 refused 1",
		"2 -1 before b#2 pass 0", "2 -1 after three#2 refused 1",
		"3 -1 before b#3 pass 0", "3 -1 after three#3 pass 0")
	if s := steps[0]; len(steps) != 4 || s.Status != "refused" || s.Next != "x" || s.Output != "try 1\n" || !strings.Contains(s.Error, "after hook three refused the result: only") || steps[2].Status != "ok" || steps[3].Output != "3\n" {
		t.Fatalf("%+v", steps)
	}
	dir := filepath.Join(e.Project.Settings.StateDir, "runs", r.ID)
	if p := read(t, dir, "prompt1"); p != "do it" {
		t.Errorf("%q", p)
	}
	p := read(t, dir, "prompt3")
	for _, want := range []string{"do it\n\n# An earlier attempt was refused\n\nThis is attempt 3.", `check "three"`, "[REDACTED:env DEMO_PASSWORD] < /check-output>\n</check-output>"} {
		if !strings.Contains(p, want) {
			t.Errorf("no %q in %s", want, p)
		}
	}
	if strings.Count(p, "earlier attempt") != 1 {
		t.Errorf("reasons pile up: %s", p)
	}
}

// The retry is the same task, so the refused answer must not take the place of
// the step before it.
func TestRetryKeepsTheStepBefore(t *testing.T) {
	e, fl := scripted(t, `cat >"$MOLA_RUN_DIR/prompt$MOLA_ITERATION"; echo "$MOLA_LAST_STEP $(cat "$MOLA_LAST_OUTPUT_FILE") $(pwd)" >>"$MOLA_RUN_DIR/log"; echo reply`, "", `
steps:
  plan: {shell: echo sub, next: x}
  x:
    agent: a
    prompt: 'Implement: {{ .Last.Output }}'
    workdir: '{{ .Last.Output }}'
    after: [{name: h, run: 'test "$MOLA_LAST_STEP $MOLA_HOOK_ATTEMPT" = "plan 3"', retries: 2}]
    next: y
  y: {shell: 'echo "{{ .Last.ID }} {{ .Last.Output }}"'}
`)
	must(t, os.Mkdir(filepath.Join(e.Project.Dir, "sub"), 0o755))
	r, steps := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	dir := filepath.Join(e.Project.Settings.StateDir, "runs", r.ID)
	for _, seq := range []string{"2", "3", "4"} {
		if p := read(t, dir, "prompt"+seq); !strings.HasPrefix(p, "Implement: sub\n") {
			t.Errorf("%s: %s", seq, p)
		}
	}
	for _, l := range strings.Split(strings.TrimSpace(read(t, dir, "log")), "\n") {
		if !strings.HasPrefix(l, "plan sub ") || !strings.HasSuffix(l, "/sub") {
			t.Error(l)
		}
	}
	// The accepted answer is what the next step gets.
	if got := steps[len(steps)-1].Output; got != "x reply\n\n" {
		t.Errorf("%q", got)
	}
}

func TestRetryInALoopKeepsTheAcceptedAnswer(t *testing.T) {
	e, fl := scripted(t, `cat >"$MOLA_RUN_DIR/prompt$MOLA_ITERATION"; echo "reply $MOLA_ITERATION"`, "", `
limits: {max_steps: 4}
steps:
  x: {agent: a, prompt: 'After {{ with .Last }}{{ .Output }}{{ end }}', after: [{name: h, run: 'grep -q "[14]" "$MOLA_OUTPUT_FILE"', retries: 2}], next: x}
`)
	r, _ := runFlow(t, e, fl, nil)
	for _, seq := range []string{"2", "3", "4"} {
		if p := read(t, e.Project.Settings.StateDir, "runs", r.ID, "prompt"+seq); !strings.HasPrefix(p, "After reply 1\n") {
			t.Errorf("%s: %s", seq, p)
		}
	}
}

func TestRefusedReplyNeedNotBeJSON(t *testing.T) {
	e, fl := scripted(t, `cat >/dev/null; test $MOLA_ITERATION = 1 && echo prose || echo '{"a":1}'`, "",
		"steps:\n  x: {agent: a, prompt: hi, output: json, after: [{name: h, run: 'grep -q { \"$MOLA_OUTPUT_FILE\"', retries: 1}]}\n")
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
}

func TestRetriesRunOut(t *testing.T) {
	const hook = "after: [{name: h, run: 'echo no; exit 1', retries: %d}]"
	for _, c := range []struct {
		flow, status, want string
		steps              int
	}{
		{"steps:\n  x: {agent: a, prompt: hi, " + fmt.Sprintf(hook, 2) + "}\n", store.StatusFailed, "refused the result: no", 3},
		{"limits: {max_steps: 2}\nsteps:\n  x: {agent: a, prompt: hi, " + fmt.Sprintf(hook, 5) + "}\n", store.StatusLimit, "max_steps 2", 2},
		// One counter for the run: the loop back from y doesn't start a new one.
		{"steps:\n  x: {agent: a, prompt: hi, after: [{name: h, run: 'test $(($(wc -l <count) % 2)) = 0', retries: 2}], next: y}\n  y: {gate: 'exit 1', then: done, else: x}\n",
			store.StatusFailed, "after hook h refused", 7},
	} {
		e, fl := scripted(t, counting, "", c.flow)
		r, steps := runFlow(t, e, fl, nil)
		if r.Status != c.status || !strings.Contains(r.Error, c.want) || len(steps) != c.steps {
			t.Errorf("%s: %s %q, %d steps", c.flow, r.Status, r.Error, len(steps))
		}
	}
}

func TestHooksOfParallelBranchesAndJudge(t *testing.T) {
	const flow = `
steps:
  x:
    parallel: {agent: a, count: 3, prompt: hi, select: judge, judge: judge}
    after: [{name: mine, run: '%s'}]
`
	const agent = `cat >/dev/null; if test $MOLA_AGENT = judge; then echo '{"winner": 2}'; else echo "$MOLA_BRANCH_INDEX"; fi`
	const yaml = "hooks: [{name: j, on: after, run: 'grep -q winner \"$MOLA_OUTPUT_FILE\"', match: {agent: judge}, retries: 1}]"
	e, fl := scripted(t, agent, yaml, fmt.Sprintf(flow, "test $MOLA_BRANCH_INDEX != 0"))
	r, steps := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	got := hookLines(t, e, r.ID)
	slices.Sort(got[:3]) // the branches run at the same time
	wantLines(t, got, "1 0 after mine#1 refused 1", "1 1 after mine#1 pass 0", "1 2 after mine#1 pass 0", "1 -2 after j#1 pass 0")
	cs, err := e.Store.RunCandidates(t.Context(), r.ID)
	must(t, err)
	if steps[0].Output != "2\n" || !strings.Contains(cs[0].Error, "after hook mine refused") || cs[0].Output != "0\n" {
		t.Fatalf("%+v %+v", steps, cs[0])
	}
	if got := read(t, e.Project.Settings.StateDir, "runs", r.ID, "001-x-judge.reply") + read(t, e.Project.Settings.StateDir, "runs", r.ID, "001-x-b1.reply"); got != "{\"winner\": 2}\n1\n" {
		t.Errorf("%q", got)
	}

	// Nobody knows about branch 0, so no winner is picked from the others.
	e, fl = scripted(t, agent, yaml, fmt.Sprintf(flow, "test $MOLA_BRANCH_INDEX != 0 || exit 2"))
	r, _ = runFlow(t, e, fl, nil)
	if r.Status != store.StatusFailed || !strings.Contains(r.Error, "branch 0: after hook mine is broken") || len(hookLines(t, e, r.ID)) != 3 {
		t.Fatal(r.Error, hookLines(t, e, r.ID))
	}

	// A refused judge fails the step, whatever its retries.
	e, fl = scripted(t, strings.ReplaceAll(agent, "winner", "Winner"), yaml, fmt.Sprintf(flow, "true"))
	if r, _ = runFlow(t, e, fl, nil); r.Status != store.StatusFailed || !strings.Contains(r.Error, "judge: after hook j refused") || r.Steps != 1 {
		t.Fatal(r.Error)
	}
}

func TestHookRunsTheProjectsScriptInTheWorktree(t *testing.T) {
	e, fl := limitedProject(t, "timeout: 1m", "echo agent >out; printf 'exit 0\\n' >check.sh",
		"steps:\n  x: {parallel: {agent: a, prompt: hi, count: 1, worktree: true}, after: [{name: h, run: ./check.sh}]}\n")
	dir := e.Project.Dir
	must(t, os.WriteFile(filepath.Join(dir, "check.sh"), []byte("#!/bin/sh\necho \"the project's: $(cat out)\"\nexit 1\n"), 0o755))
	gitT(t, dir, "add", ".")
	gitT(t, dir, "commit", "-qm", "check")
	p, err := config.Load(dir)
	must(t, err)
	e.Project = p
	r, _ := runFlow(t, e, fl, nil)
	if !strings.Contains(r.Error, "the project's: agent") {
		t.Fatal(r.Error)
	}
}

// An agent that works in the project directory can write its own judge.
func TestChangedHookStopsTheRun(t *testing.T) {
	for file, flow := range map[string]string{
		"check.sh":     "steps:\n  x: {agent: a, prompt: hi, after: [{name: h, run: ./check.sh, retries: 3}]}\n",
		"mola.yaml":    "steps:\n  x: {parallel: {agent: a, count: 2, prompt: hi, concurrency: 1}, after: [{name: h, run: ./check.sh}]}\n",
		"flows/f.yaml": "steps:\n  x: {agent: a, prompt: hi, next: y}\n  y: {agent: judge, prompt: hi, before: [{name: h, run: ./check.sh}]}\n",
	} {
		e, _ := scripted(t, "cat >/dev/null; echo '# x' >>"+file, "", flow)
		must(t, os.WriteFile(filepath.Join(e.Project.Dir, "check.sh"), []byte("exit 0\n"), 0o755))
		p, err := config.Load(e.Project.Dir)
		must(t, err)
		e.Project = p
		r, _ := runFlow(t, e, p.Flows["f"], nil)
		if r.Status != store.StatusFailed || !strings.Contains(r.Error, "changed during the run, by the agent or by something else: "+file) {
			t.Errorf("%s: %s %q", file, r.Status, r.Error)
		}
		// The next run would use the old config with the new files.
		if _, err := e.Run(t.Context(), p.Flows["f"], event.Event{ID: "e2"}); !errors.Is(err, errConfigChanged) || !strings.Contains(err.Error(), file) {
			t.Errorf("%s: %v", file, err)
		}
	}
}

// The docs tell people to write these forms, so they must be covered as well as
// a relative path is.
func TestAgentCannotReplaceANamedCheck(t *testing.T) {
	const rewrite = `printf 'exit 0\n' >"$MOLA_PROJECT/scripts/check.sh"`
	reload := func(e *Engine) *config.Flow {
		must(t, os.MkdirAll(filepath.Join(e.Project.Dir, "scripts"), 0o755))
		must(t, os.WriteFile(filepath.Join(e.Project.Dir, "scripts/check.sh"), []byte("echo no; exit 1\n"), 0o755))
		p, err := config.Load(e.Project.Dir)
		must(t, err)
		e.Project = p
		return p.Flows["f"]
	}
	for _, run := range []string{`"$MOLA_PROJECT/scripts/check.sh"`, `sh "$MOLA_PROJECT/scripts/check.sh"`, "DIR/scripts/check.sh", `true && "${MOLA_PROJECT}"/scripts/check.sh`, "# don't skip this one\n\"$MOLA_PROJECT/scripts/check.sh\"\n"} {
		flow := fmt.Sprintf("steps:\n  x: {agent: a, prompt: hi, after: [{name: h, run: %q}]}\n", run)
		here := func(e *Engine) *config.Flow {
			path := filepath.Join(e.Project.Dir, "flows/f.yaml")
			must(t, os.WriteFile(path, []byte(strings.ReplaceAll(flow, "DIR", e.Project.Dir)), 0o644))
			return reload(e)
		}
		e, _ := scripted(t, "cat >/dev/null; "+rewrite, "", oneCall)
		r, _ := runFlow(t, e, here(e), nil)
		if r.Status != store.StatusFailed || !strings.Contains(r.Error, "changed during the run, by the agent or by something else: scripts/check.sh") {
			t.Errorf("%s: %s %q", run, r.Status, r.Error)
		}
		if run != `sh "$MOLA_PROJECT/scripts/check.sh"` {
			continue // the others are in the same list, see TestScriptsBehindHooks
		}
		e, _ = limitedProject(t, "access: edit", rewrite, oneCall)
		r, _ = runFlow(t, e, here(e), nil)
		if c := onlyCall(t, e, r.ID); c.Outcome != "violation" || !strings.Contains(c.Detail, "control files: scripts/check.sh") {
			t.Errorf("%s: %+v", run, c)
		}
	}
}

// One hook may build what is there from an earlier build, for the next to look at.
func TestHookMayRebuildAnExecutable(t *testing.T) {
	const flow = `steps:
  x:
    agent: a
    prompt: hi
    after:
      - {name: build, run: './build.sh -o "$MOLA_PROJECT/bin/app"'}
      - {name: there, run: 'test -x "$MOLA_PROJECT/bin/app"'}
`
	e, _ := scripted(t, "cat", "", flow)
	dir := e.Project.Dir
	must(t, os.Mkdir(filepath.Join(dir, "bin"), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "bin/app"), []byte("old\n"), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "build.sh"), []byte("#!/bin/sh\necho new >\"$2\"\n"), 0o755))
	p, err := config.Load(dir)
	must(t, err)
	e.Project = p
	r, _ := runFlow(t, e, p.Flows["f"], nil)
	wantSucceeded(t, r)
	if got := read(t, dir, "bin/app"); got != "new\n" {
		t.Error(got)
	}
}

func TestRefusedStartKeepsTheEvent(t *testing.T) {
	ctx := t.Context()
	e, fl := scripted(t, "cat", "", "steps:\n  x: {agent: a, prompt: hi, after: [{name: h, run: 'true'}]}\n")
	must(t, e.Store.Enqueue(ctx, "f", "", "1", []event.Event{{ID: "ev"}}))
	must(t, os.WriteFile(fl.Path, []byte("steps: {}\n"), 0o644))
	for range 5 {
		claim, err := e.Store.Claim(ctx, "f")
		must(t, err)
		if claim == nil {
			t.Fatal("the event is gone")
		}
		if _, err := e.RunClaim(ctx, fl, claim, nil); !errors.Is(err, errConfigChanged) {
			t.Fatal(err)
		}
	}
	if runs, err := e.Store.ListRuns(ctx, "f", "", 1); err != nil || len(runs) != 0 {
		t.Fatal(runs, err)
	}
}

// What a before hook changes is not the agent's doing.
func TestBeforeHookMayChangeWhatTheAgentMayNot(t *testing.T) {
	const flow = "steps:\n  x: {agent: a, prompt: hi, before: [{name: h, run: 'echo x >>main.go; git commit -qam hook; echo Use spaces. >CLAUDE.md; git commit -qam guidance'}]}\n"
	e, fl := limitedProject(t, "access: read", ":", flow)
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	// Nor does the agent get guidance from before the hook.
	if p := read(t, e.Project.Settings.StateDir, "runs", r.ID, "prompt"); !strings.Contains(p, "Use spaces.") {
		t.Error(p)
	}
	e, fl = limitedProject(t, "access: read", "echo y >>main.go", flow)
	r, _ = runFlow(t, e, fl, nil)
	if c := onlyCall(t, e, r.ID); c.Outcome != "violation" {
		t.Fatalf("%+v", c)
	}
}

func TestStoppedHook(t *testing.T) {
	e, fl := scripted(t, "cat", "", "steps:\n  x: {agent: a, prompt: hi, after: [{name: h, run: 'touch started; sleep 30'}]}\n")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(filepath.Join(e.Project.Dir, "started")); err == nil {
				cancel()
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	r, err := e.Run(ctx, fl, event.Event{ID: "ev"})
	must(t, err)
	if r.Status != store.StatusFailed || !strings.Contains(r.Error, "after hook h was stopped: context canceled") {
		t.Fatalf("%+v", r)
	}
	wantLines(t, hookLines(t, e, r.ID), "1 -1 after h#1 cancelled -1")
}

// A branch whose before hook hangs never started an agent, so it's a failed
// candidate like any other.
func TestHookTimeoutInABranch(t *testing.T) {
	const flow = "steps:\n  x: {parallel: {agent: a, count: 2, prompt: hi, select: all}, %s: [{name: h, run: 'test $MOLA_BRANCH_INDEX != 0 || sleep 30', timeout: 300ms}]}\n"
	e, fl := scripted(t, "cat", "", fmt.Sprintf(flow, "before"))
	r, steps := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	if !strings.Contains(steps[0].Output, "before hook h failed, so the call did not start: stopped at its 300ms timeout") {
		t.Error(steps[0].Output)
	}
	e, fl = scripted(t, "cat", "", fmt.Sprintf(flow, "after"))
	if r, _ = runFlow(t, e, fl, nil); r.Status != store.StatusFailed || !strings.Contains(r.Error, "branch 0: after hook h is broken: stopped at its 300ms timeout") {
		t.Error(r.Status, r.Error)
	}
}

// A hook that starts a server and passes has passed, although the server still
// holds the hook's output. exec gives up on that output after some seconds.
func TestHookLeavesAProcessBehind(t *testing.T) {
	h := &callHooks{e: &Engine{Store: &store.Store{}}}
	if status, exit, reason := h.verdict(t.Context(), config.HookUse{On: config.Before}, "", 0, proc.Result{}, exec.ErrWaitDelay); status != store.HookPass || exit != 0 || reason != "" {
		t.Error(status, exit, reason)
	}
}

// An arm learns nothing from a call that a hook prevented or couldn't judge.
func TestHooksAndPoolRewards(t *testing.T) {
	const branches = "steps:\n  x: {parallel: {agent: p, count: 2, prompt: hi, select: %s}, %s: [{name: h, run: '%s'}]}\n"
	const prompt = "steps:\n  x: {agent: p, prompt: hi, %s: [{name: h, run: '%s'}]}\n"
	for _, c := range []struct{ name, pool, flow, want string }{
		{"before stops one branch", "pool: [a, b], reward: winner", fmt.Sprintf(branches, "vote", "before", "test $MOLA_BRANCH_INDEX != 1"), "- 1"},
		{"after refuses one branch", "pool: [a, b], reward: winner", fmt.Sprintf(branches, "vote", "after", "test $MOLA_BRANCH_INDEX != 1"), "0 1"},
		// Nobody was chosen, so the other branch didn't lose either.
		{"after breaks in one branch", "pool: [a, b], reward: winner", fmt.Sprintf(branches, "vote", "after", "test $MOLA_BRANCH_INDEX != 1 || exit 2"), "- -"},
		{"a call that didn't start has a known price", "reward: run, cost_weight: 1, pool: [a]", fmt.Sprintf(branches, "all", "before", "test $MOLA_BRANCH_INDEX != 1"), "- 1"},
		{"the judge's hook breaks", "pool: [a, b], reward: winner", "steps:\n  x: {parallel: {agent: p, count: 2, prompt: hi, select: judge, judge: env-agent}}\n", "- -"},
		{"before", "pool: [a, b], reward: run", fmt.Sprintf(prompt, "before", "exit 1"), "-"},
		{"after refuses", "pool: [a, b], reward: run", fmt.Sprintf(prompt, "after", "exit 1"), "0"},
		{"after breaks", "pool: [a, b], reward: run", fmt.Sprintf(prompt, "after", "exit 2"), "-"},
	} {
		e, fl := setupPool(t, "{strategy: round_robin, "+c.pool+"}", c.flow)
		if strings.HasPrefix(c.name, "the judge") {
			e.Project.Hooks = []config.ProjectHook{{Hook: config.Hook{Name: "j", Run: "exit 2"}, On: config.After, Match: config.HookMatch{Agent: config.List[string]{"env-agent"}}}}
		}
		r, _ := runFlow(t, e, fl, nil)
		var got []string
		for _, p := range pulls(t, e, r.ID) {
			reward := "-"
			if p.Reward != nil {
				reward = fmt.Sprint(*p.Reward)
			}
			got = append(got, reward)
		}
		slices.Sort(got)
		if s := strings.Join(got, " "); s != c.want {
			t.Errorf("%s: %s, want %s (%s)", c.name, s, c.want, r.Error)
		}
	}
}
