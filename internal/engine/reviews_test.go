package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/harness"
	"github.com/mlloyd5/mola/internal/store"
)

// reviewer is a stub. The flow's prompt is the shell code it runs, which can
// use reply to answer with the given findings and the right marker.
const reviewer = `
prompt=$(cat)
marker=$(tail -n 1 "$MOLA_REVIEW_INPUT")
reply() {
	verdict=approve; [ -z "$1" ] || verdict=needs-attention
	printf '{"verdict":"%s","summary":"read it","findings":[%s],"end_marker":"%s"}\n' "$verdict" "$1" "${2-$marker}"
}
finding() { # severity file start end
	printf '{"severity":"%s","title":"%s problem","file":"%s","line_start":%s,"line_end":%s,"body":"b","recommendation":""}' "$1" "$1" "$2" "$3" "$4"
}
eval "$(printf '%s\n' "$prompt" | sed -n 's/^RUN: //p')"
`

// reviewFlow is a project in Git with a three line a.go and a change to review.
func reviewFlow(t *testing.T, step string, yaml ...string) (*Engine, *config.Flow) {
	t.Helper()
	e, fl := scripted(t, reviewer, strings.Join(yaml, "\n"), "steps:\n  look:\n    output: review\n    review_input: change.diff\n"+step+"\n")
	dir := e.Project.Dir
	must(t, os.WriteFile(filepath.Join(dir, "a.go"), []byte("1\n2\n3\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "change.diff"), []byte("+++ a.go\n+3"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".mola/\n"), 0o644))
	gitT(t, dir, "init", "-q")
	gitT(t, dir, "add", ".")
	gitT(t, dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "all")
	return e, fl
}

func branches(scripts ...string) string {
	out := "    next: report\n    parallel:\n      agent: a\n      branches:\n"
	for _, s := range scripts {
		b, _ := json.Marshal("Look for bugs.\nRUN: " + s)
		out += "        - prompt: " + string(b) + "\n"
	}
	return out
}

const report = `  report: {shell: 'echo "{{ .Steps.look.Complete }} {{ len .Steps.look.Findings }} {{ len .Steps.look.High }} {{ len .Steps.look.Invalid }}{{ range .Steps.look.Incomplete }} b{{ .Branch }}{{ end }}{{ range .Steps.look.Findings }} {{ .Location }}{{ end }}"'}`

func TestReviewFindingsAreCheckedAndSaved(t *testing.T) {
	e, fl := reviewFlow(t, branches(
		`reply "$(finding low ./a.go 2 null),$(finding high a.go 2 3),$(finding high a.go 3 9),$(finding critical none.go null null)"`,
		`reply "$(finding medium "$MOLA_PROJECT/a.go" null null)"`,
		`reply ""`)+report)
	r, steps := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	if got := strings.TrimSpace(steps[1].Output); got != "true 3 1 2 a.go:2-3 a.go a.go:2" {
		t.Error("templates saw", got)
	}
	found, err := e.Store.Findings(t.Context(), store.FindingFilter{Run: r.ID})
	must(t, err)
	var got []string
	for _, f := range found {
		got = append(got, fmt.Sprintf("%d %s %s %s g%d %s", f.ID, f.Severity, f.Location(), f.Status, f.Group, f.Reason))
		if len(f.Head) != 40 || f.Dirty || f.Agent != "a" {
			t.Errorf("%+v", f)
		}
	}
	want := []string{
		"4 critical none.go invalid g4 there is no such file",
		"2 high a.go:2-3 candidate g1 ",
		"3 high a.go:3-9 invalid g3 the file has only 3 lines",
		"5 medium a.go candidate g5 ",
		"1 low a.go:2 candidate g1 ",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	var out struct {
		Complete bool
		Reviews  []store.Report
		Findings []store.Finding
	}
	must(t, json.Unmarshal([]byte(steps[0].Output), &out))
	if !out.Complete || len(out.Reviews) != 3 || out.Reviews[2].Verdict != "approve" || out.Findings[0].ID != 2 {
		t.Errorf("%+v", out)
	}
}

// None of these may look like a clean review.
func TestIncompleteReviews(t *testing.T) {
	for name, c := range map[string]struct{ script, detail string }{
		"prose":            {`echo "Looks good to me."`, "review schema"},
		"nothing":          {`true`, "the reply is empty"},
		"cut off":          {`reply "" | head -c 40`, "review schema"},
		"fenced":           {"echo '```json'; reply ''; echo '```'", "review schema"},
		"no marker":        {`reply "" ""`, "didn't read all of it"},
		"wrong marker":     {`reply "" end-of-file`, "didn't read all of it"},
		"failed":           {`reply ""; echo broken >&2; exit 3`, "broken"},
		"changed a file":   {`echo 4 >>a.go; reply ""`, "a reviewer must not change anything"},
		"changed silently": {`echo 4 >new.go`, "a reviewer must not change anything"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// Alone, so that it can't blame the other for a change.
			e, fl := reviewFlow(t, branches(c.script, `reply ""`)+"      concurrency: 1\n"+report)
			if strings.HasPrefix(name, "changed") {
				e, fl = reviewFlow(t, branches(`reply ""`, c.script)+"      concurrency: 1\n"+report)
				fl.Step("look").Parallel.Branches[0].Workdir = t.TempDir()
			}
			r, steps := runFlow(t, e, fl, nil)
			wantSucceeded(t, r)
			if got := strings.TrimSpace(steps[1].Output); !strings.HasPrefix(got, "false 0 0 0 b") {
				t.Error("templates saw", got)
			}
			reports, err := e.Store.Reports(t.Context(), r.ID, "")
			must(t, err)
			bad := reports[0]
			if bad.Complete {
				bad = reports[1]
			}
			if bad.Complete || !strings.Contains(bad.Detail, c.detail) || bad.Verdict != "" {
				t.Errorf("%+v", bad)
			}
			calls, err := e.Store.Invocations(t.Context(), r.ID)
			must(t, err)
			for _, call := range calls {
				if (call.Outcome == string(harness.OK)) != (call.Branch != bad.Branch) {
					t.Error("the call log says", call.Branch, call.Outcome)
				}
			}
		})
	}
}

func TestReviewNeedsOneCompleteReviewer(t *testing.T) {
	e, fl := reviewFlow(t, "    agent: a\n    prompt: 'RUN: echo fine'\n    next: report\n"+report)
	r, steps := runFlow(t, e, fl, nil)
	if r.Status != store.StatusFailed || !strings.Contains(r.Error, "incomplete review") || len(steps) != 1 {
		t.Fatal(r.Status, r.Error)
	}
	if call := onlyCall(t, e, r.ID); call.Outcome != string(harness.Incomplete) {
		t.Error(call.Outcome, call.Detail)
	}
	reports, err := e.Store.Reports(t.Context(), r.ID, "")
	must(t, err)
	if len(reports) != 1 || reports[0].Complete || reports[0].Branch != -1 || reports[0].Agent != "a" {
		t.Errorf("%+v", reports)
	}
	var out struct{ Complete bool }
	if err := json.Unmarshal([]byte(steps[0].Output), &out); err != nil || out.Complete {
		t.Error(steps[0].Output, err)
	}
}

// Another agent that times out may have been in the middle of something, so
// its run stops. A reviewer that changed nothing wasn't.
func TestReviewerTimeout(t *testing.T) {
	// Only the slow reviewer has a timeout, and it does what it does first of
	// all, so that a busy machine can't change the result.
	slow := func(script string, timeout time.Duration) (*store.Run, []store.StepRecord) {
		e, fl := reviewFlow(t, branches(`reply ""`, "")+report)
		e.Project.Harnesses["slow"] = config.HarnessDef{Command: []string{"sh", "-c", script}}
		e.Project.Agents["slow"] = config.Agent{Harness: "slow", Timeout: config.Duration(timeout)}
		fl.Step("look").Parallel.Branches[0].Workdir = t.TempDir()
		fl.Step("look").Parallel.Branches[1].Agent = "slow"
		return runFlow(t, e, fl, nil)
	}
	r, steps := slow("exec sleep 60", 200*time.Millisecond)
	wantSucceeded(t, r)
	if got := strings.TrimSpace(steps[1].Output); got != "false 0 0 0 b1" {
		t.Error(got)
	}
	r, _ = slow("echo 4 >>a.go; exec sleep 60", 3*time.Second)
	if r.Status != store.StatusFailed || !strings.Contains(r.Error, "timed out") {
		t.Error("a reviewer that was changing files:", r.Status, r.Error)
	}
}

func TestReviewInput(t *testing.T) {
	step := "    agent: a\n    prompt: |\n      RUN: cp \"$MOLA_REVIEW_INPUT\" \"$MOLA_RUN_DIR/seen\"; printf '%s' \"$prompt\" >\"$MOLA_RUN_DIR/prompt\"; reply \"$(finding low \"$MOLA_REVIEW_INPUT\" 2 2)\"\n"
	e, fl := reviewFlow(t, step)
	input := filepath.Join(e.Project.Dir, "change.diff")
	t.Setenv("MY_API_TOKEN", "hunter2hunter2hunter2")
	e.Store.Secrets = e.Project.Secrets()
	must(t, os.WriteFile(input, []byte("+++ a.go\n+key = hunter2hunter2hunter2"), 0o644))
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	runDir := filepath.Join(e.Project.Settings.StateDir, "runs", r.ID)
	seen, err := os.ReadFile(filepath.Join(runDir, "seen"))
	must(t, err)
	lines := strings.Split(strings.TrimSuffix(string(seen), "\n"), "\n")
	if len(lines) != 3 || lines[0] != "+++ a.go" || !strings.HasPrefix(lines[2], "end-") || strings.Contains(string(seen), "hunter2") {
		t.Errorf("%q", seen)
	}
	prompt, err := os.ReadFile(filepath.Join(runDir, "prompt"))
	must(t, err)
	if strings.Contains(string(prompt), lines[2]) || !strings.Contains(string(prompt), "It has 2 lines") || !strings.Contains(string(prompt), `"additionalProperties": false`) {
		t.Errorf("%s", prompt)
	}
	found, err := e.Store.Findings(t.Context(), store.FindingFilter{})
	must(t, err)
	if len(found) != 1 || found[0].File != "change.diff" || found[0].Status != store.FindingCandidate {
		t.Errorf("a finding about the text itself: %+v", found)
	}

	for text, want := range map[string]string{" \n": "is empty, so there is nothing to review", "": "is empty", "-": "no such file"} {
		must(t, os.WriteFile(input, []byte(text), 0o644))
		if text == "-" {
			must(t, os.Remove(input))
		}
		r, _ := runFlow(t, e, fl, nil)
		calls, err := e.Store.Invocations(t.Context(), r.ID)
		must(t, err)
		if r.Status != store.StatusFailed || !strings.Contains(r.Error, want) || len(calls) != 0 {
			t.Errorf("%q: %s %s, %d calls", text, r.Status, r.Error, len(calls))
		}
	}
}

// A check that refuses the review sends the step back. Only the visit that
// counts is saved, and a later one doesn't show the findings of the first.
func TestReviewIsDoneAgain(t *testing.T) {
	step := `    agent: a
    prompt: |
      RUN: case "$prompt" in *"attempt "[2]*) reply "";; *) reply "$(finding high a.go 1 1)";; esac
    after: [{name: calm, retries: 1, run: 'grep -q approve "$MOLA_OUTPUT_FILE" || { echo no; exit 1; }'}]
    next: report
` + report
	e, fl := reviewFlow(t, step)
	r, steps := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	if got := strings.TrimSpace(steps[2].Output); got != "true 0 0 0" {
		t.Error(got)
	}
	reports, err := e.Store.Reports(t.Context(), r.ID, "")
	must(t, err)
	if len(reports) != 1 || reports[0].Seq != 2 {
		t.Errorf("%+v", reports)
	}
}

// Claude Code takes the schema as an option, can read the copy and answers in
// a field of its own.
func TestReviewWithAStructuredAnswer(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	must(t, os.WriteFile(filepath.Join(bin, "claude"), []byte(`#!/bin/sh
cat >"$MOLA_RUN_DIR/prompt"
printf '<%s>' "$@" >"$MOLA_RUN_DIR/args"
printf '{"subtype":"success","result":"","structured_output":{"verdict":"approve","summary":"ok","findings":[],"end_marker":"%s"}}' "$(tail -n 1 "$MOLA_REVIEW_INPUT")"
`), 0o755))
	e, fl := reviewFlow(t, "    agent: a\n    prompt: Look.\n")
	e.Project.Agents["a"] = config.Agent{Harness: "claude-code", Policy: config.Policy{Access: harness.AccessRead}}
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	runDir := filepath.Join(e.Project.Settings.StateDir, "runs", r.ID)
	args, err := os.ReadFile(filepath.Join(runDir, "args"))
	must(t, err)
	if !strings.Contains(string(args), "<--json-schema><{") || !strings.Contains(string(args), "<--add-dir><"+filepath.Join(runDir, "001-look.review")+">") {
		t.Error(string(args))
	}
	prompt, err := os.ReadFile(filepath.Join(runDir, "prompt"))
	must(t, err)
	if strings.Contains(string(prompt), "additionalProperties") {
		t.Error("the prompt repeats the schema")
	}
}

// located runs the review and lists its findings as "file:lines status reason".
func located(t *testing.T, e *Engine, fl *config.Flow) (*store.Run, []string) {
	t.Helper()
	r, _ := runFlow(t, e, fl, nil)
	found, err := e.Store.Findings(t.Context(), store.FindingFilter{Run: r.ID})
	must(t, err)
	var out []string
	for _, f := range found {
		out = append(out, strings.TrimSpace(f.Location()+" "+f.Status+" "+f.Reason))
	}
	slices.Sort(out)
	return r, out
}

const unchecked = " candidate only the reviewed change has this file, so Mola did not check the lines"

// The work on a branch is usually committed, so HEAD no longer has what it
// removed. That can be the problem.
func TestFindingsAboutWhatACommitRemoved(t *testing.T) {
	e, fl := reviewFlow(t, branches(`reply "$(finding critical lib/auth.txt 1 2),$(finding high a/lib/old.txt null null),$(finding low b/lib/new.txt 3 3),$(finding low lib/auth.txt 2 1),$(finding low lib/other.txt 1 1)"`)+report)
	dir := e.Project.Dir
	commit := func() {
		gitT(t, dir, "add", ".")
		gitT(t, dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "x")
	}
	must(t, os.Mkdir(filepath.Join(dir, "lib"), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "lib", "auth.txt"), []byte("check\nit\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "lib", "old.txt"), []byte("1\n2\n3\n"), 0o644))
	commit()
	base := strings.TrimSpace(gitT(t, dir, "rev-parse", "HEAD"))
	gitT(t, dir, "rm", "-q", "lib/auth.txt")
	gitT(t, dir, "mv", "lib/old.txt", "lib/new.txt")
	commit()
	must(t, os.WriteFile(filepath.Join(dir, "change.diff"), []byte(gitT(t, dir, "diff", "-M", base, "HEAD")), 0o644))
	r, got := located(t, e, fl)
	wantSucceeded(t, r)
	wantLines(t, got, "lib/auth.txt:1-2"+unchecked, "lib/auth.txt:2-1 invalid these lines can't exist", "lib/new.txt:3 candidate",
		"lib/old.txt"+unchecked, "lib/other.txt:1 invalid there is no such file")
}

// A worktree starts at HEAD and lacks an uncommitted change. The diff still
// says which files and lines there are.
func TestFindingsAboutAChangeThatTheWorktreeLacks(t *testing.T) {
	e, fl := reviewFlow(t, "    parallel: {agent: a, count: 1, worktree: true, prompt: 'RUN: reply \"$(finding critical new.go 1 1),$(finding high a.go 5 5),$(finding low a.go 6 6)\"'}\n    next: report\n"+report)
	dir := e.Project.Dir
	must(t, os.WriteFile(filepath.Join(dir, "a.go"), []byte("1\n2\n3\n4\n5\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "new.go"), []byte("1\n"), 0o644))
	gitT(t, dir, "add", "-N", "new.go")
	must(t, os.WriteFile(filepath.Join(dir, "change.diff"), []byte(gitT(t, dir, "diff")), 0o644))
	r, got := located(t, e, fl)
	wantSucceeded(t, r)
	wantLines(t, got, "a.go:5 candidate", "a.go:6 invalid the file has only 5 lines", "new.go:1"+unchecked)
}

func TestFindingsInAnAttachedRepo(t *testing.T) {
	lib := t.TempDir()
	up := "../" + filepath.Base(lib) // both are folders of this test
	e, fl := reviewFlow(t, strings.ReplaceAll("    agent: a\n    repos: [lib]\n    next: report\n    prompt: 'RUN: reply \"$(finding critical o.go 1 1),$(finding high ../lib/o.go 2 2),$(finding medium ../lib/sub/p.go 1 1),$(finding low ../lib/none.go 1 1),$(finding low ../a.go 1 1)\"'\n", "../lib", up)+report, "repos: {lib: "+lib+"}")
	must(t, os.MkdirAll(filepath.Join(lib, "sub"), 0o755))
	must(t, os.WriteFile(filepath.Join(lib, "o.go"), []byte("1\n2\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(lib, "sub", "p.go"), []byte("1\n"), 0o644))
	gitT(t, lib, "init", "-q")
	r, got := located(t, e, fl)
	wantSucceeded(t, r)
	lib, err := filepath.EvalSymlinks(lib)
	must(t, err)
	wantLines(t, got, up+"/none.go:1 invalid there is no such file", "../a.go:1 invalid there is no such file",
		filepath.Join(lib, "o.go")+":1 candidate", filepath.Join(lib, "o.go")+":2 candidate", filepath.Join(lib, "sub", "p.go")+":1 candidate")
}

// If nothing that a reviewer objects to exists, it looked at something else,
// and no list of findings would show that it had any.
func TestReviewWithOnlyInvalidFindings(t *testing.T) {
	e, fl := reviewFlow(t, branches(`reply ""`, `reply "$(finding critical new.go 1 1),$(finding high a.go 30 31)"`)+report)
	r, steps := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	if got := strings.TrimSpace(steps[1].Output); got != "false 0 0 0 b1" {
		t.Error("templates saw", got)
	}
	reports, err := e.Store.Reports(t.Context(), r.ID, "")
	must(t, err)
	if d := reports[1].Detail; !strings.Contains(d, "Does the workdir have the change? new.go:1 (there is no such file), a.go:30-31 (the file has only 3 lines)") {
		t.Error(d)
	}
}

// If Mola can't check a finding, that says nothing against it.
func TestFindingThatMolaCannotCheck(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read everything")
	}
	e, fl := reviewFlow(t, branches(`reply "$(finding critical locked 7 7)"`)+report)
	must(t, os.WriteFile(filepath.Join(e.Project.Dir, ".gitignore"), []byte(".mola/\nlocked\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(e.Project.Dir, "locked"), nil, 0))
	r, got := located(t, e, fl)
	wantSucceeded(t, r)
	if len(got) != 1 || !strings.HasPrefix(got[0], "locked:7 candidate Mola could not check the file: ") {
		t.Error(got)
	}
}

// The state directory isn't part of the workspace that Mola compares, so a
// reviewer could change what it was given to read, or what others were.
func TestReviewerChangesTheInput(t *testing.T) {
	// Not forever, in case the other never gets there.
	const await = `await() { i=0; until [ -s "$1" ] || [ $((i += 1)) -gt 300 ]; do sleep 0.1; done; }; `
	const wait = await + `await "$MOLA_RUN_DIR/ready"; `
	for name, c := range map[string]struct{ first, second, want string }{
		"own":      {`echo "$marker" >"$MOLA_REVIEW_INPUT"; reply ""`, `reply ""`, "false 0 0 0 b0"},
		"link":     {`cp "$MOLA_REVIEW_INPUT" "$MOLA_RUN_DIR/x"; ln -sf "$MOLA_RUN_DIR/x" "$MOLA_REVIEW_INPUT"; reply ""`, `reply ""`, "false 0 0 0 b0"},
		"another":  {await + `f="$MOLA_RUN_DIR/001-look.review/b1/input.diff"; await "$f"; echo "$marker" >"$f"; echo 1 >"$MOLA_RUN_DIR/ready"; reply ""`, wait + `reply ""`, "false 0 0 0 b1"},
		"separate": {`echo "$marker" >"$MOLA_REVIEW_INPUT"; echo 1 >"$MOLA_RUN_DIR/ready"; reply ""`, wait + `grep -q "^+3" "$MOLA_REVIEW_INPUT" && reply ""`, "false 0 0 0 b0"},
	} {
		t.Run(name, func(t *testing.T) {
			e, fl := reviewFlow(t, branches(c.first, c.second)+report)
			r, steps := runFlow(t, e, fl, nil)
			wantSucceeded(t, r)
			if got := strings.TrimSpace(steps[1].Output); got != c.want {
				t.Error("templates saw", got)
			}
		})
	}
}

// A reply can be as long as it likes, but not the error about it.
func TestErrorAboutAReplyIsShortAndRedacted(t *testing.T) {
	const token = "hunter2SECRETSECRETtail99"
	e, fl := reviewFlow(t, "    agent: a\n    prompt: |\n      RUN: printf '{\"%s%s%s\":1}' \"$(printf '%0440d' 0)\" \"$MY_API_TOKEN\" \"$(printf '%0500000d' 0)\"\n")
	t.Setenv("MY_API_TOKEN", token)
	e.Store.Secrets = e.Project.Secrets()
	r, _ := runFlow(t, e, fl, nil)
	if r.Status != store.StatusFailed || len(r.Error) > 1000 || !strings.Contains(r.Error, "review schema") || strings.Contains(r.Error, "hunter2") {
		t.Errorf("%d bytes: %.900s", len(r.Error), r.Error)
	}
}

// Without a comparison nobody knows what a reviewer was in the middle of when
// its time was up, so its run stops like any other.
func TestReviewerTimeoutWithoutAComparison(t *testing.T) {
	for name, script := range map[string]string{
		"the repository is gone": "mv .git .gitx; exec sleep 60",
		"outside Git":            "exec sleep 60",
	} {
		t.Run(name, func(t *testing.T) {
			e, fl := reviewFlow(t, branches(`reply ""`, "")+report)
			dir := e.Project.Dir
			if name == "outside Git" {
				dir = t.TempDir()
			}
			e.Project.Harnesses["slow"] = config.HarnessDef{Command: []string{"sh", "-c", script}}
			e.Project.Agents["slow"] = config.Agent{Harness: "slow", Timeout: config.Duration(2 * time.Second)}
			fl.Step("look").Parallel.Branches[0].Workdir = t.TempDir()
			fl.Step("look").Parallel.Branches[1].Agent = "slow"
			fl.Step("look").Parallel.Branches[1].Workdir = dir
			r, _ := runFlow(t, e, fl, nil)
			if r.Status != store.StatusFailed || !strings.Contains(r.Error, "timed out") {
				t.Error(r.Status, r.Error)
			}
		})
	}
}
