package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/store"
)

// acceptedFlow does what its event says, in the project's own checkout.
const acceptedFlow = `
start: begin
steps:
  begin: {shell: git rev-parse HEAD, next: build}
  build: {shell: '{{ .Event.build }}', next: review}
  review:
    agent: a
    output: review
    review_base: '{{ .Steps.begin.Output }}'
    prompt: "Look for bugs.\nRUN: {{ .Event.review }}"
    next: late
  late: {shell: '{{ .Event.late }}', next: accept}
  accept: {accept: {checks: [tests], review: review}}
`

const acceptedYAML = `
checks:
  tests: {run: 'test ! -e broken || { echo it is broken; exit 1; }', timeout: 5s}
  own: {run: 'echo "$MOLA_HOOK:$MOLA_AGENT:$MOLA_OUTPUT_FILE" >>"$MOLA_RUN_DIR/own"; test "$(pwd -P)" = "$(cd "$MOLA_WORKDIR" && pwd -P)"'}
  slow: {run: sleep 30, timeout: 200ms}
  odd: {run: exit 7}
`

// commits is a project in Git, whose flow f has the given YAML.
func commits(t *testing.T, yaml, flow string) (*Engine, *config.Flow) {
	t.Helper()
	e, fl := scripted(t, reviewer, yaml, flow)
	dir := e.Project.Dir
	must(t, os.WriteFile(filepath.Join(dir, "a.go"), []byte("1\n2\n3\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".mola/\n"), 0o644))
	gitT(t, dir, "init", "-q", "-b", "main")
	gitT(t, dir, "config", "user.name", "t")
	gitT(t, dir, "config", "user.email", "t@t")
	gitT(t, dir, "add", ".")
	gitT(t, dir, "commit", "-qm", "all")
	return e, fl
}

func work(build, review, late, check string) map[string]any {
	if build == "" {
		build = "echo 4 >>a.go; git commit -qam work"
	}
	if review == "" {
		review = `reply ""`
	}
	if late == "" {
		late = "true"
	}
	return map[string]any{"issue": "t-1", "build": build, "review": review, "late": late, "check": check}
}

func accepting(t *testing.T, e *Engine, fl *config.Flow, ev map[string]any) (*store.Run, Acceptance) {
	t.Helper()
	r, steps := runFlow(t, e, fl, ev)
	wantSucceeded(t, r) // work that isn't accepted is no failure of the run
	a, ok := ParseAcceptance(steps[len(steps)-1].Output)
	if !ok || steps[len(steps)-1].Kind != config.KindAccept {
		t.Fatalf("%+v", steps[len(steps)-1])
	}
	if a.Accepted != (len(a.Reasons) == 0) || a.Left == "" || strings.Contains(a.Left, "\n") {
		t.Errorf("%+v", a)
	}
	return r, a
}

func TestAccept(t *testing.T) {
	e, fl := commits(t, acceptedYAML, acceptedFlow)
	r, a := accepting(t, e, fl, work("", `reply "$(finding low a.go 4 4)"`, "", "own"))
	head := strings.TrimSpace(gitT(t, e.Project.Dir, "rev-parse", "HEAD"))
	if !a.Accepted || a.Commit != head || len(a.Low) != 1 || len(a.Checks) != 2 || a.Checks[0].Name != "tests" || a.Checks[1].Name != "own" || a.Checks[1].Status != store.HookPass {
		t.Fatalf("%+v", a)
	}
	if got := read(t, e.Project.Settings.StateDir, "runs", r.ID, "own"); got != "own::\n" {
		t.Error(got)
	}
	// The reviewers read the commits, and the database says which.
	reports, err := e.Store.Reports(t.Context(), r.ID, "")
	must(t, err)
	if base := strings.TrimSpace(gitT(t, e.Project.Dir, "rev-parse", "HEAD~1")); len(reports) != 1 || reports[0].Base != base || reports[0].Head != head {
		t.Errorf("%+v", reports)
	}
	if diff := read(t, e.Project.Settings.StateDir, "runs", r.ID, "003-review.diff"); !strings.HasPrefix(diff, "diff --git a/a.go b/a.go") || !strings.HasSuffix(diff, "+4\n") {
		t.Error(diff)
	}
	// A manual flow has no ticket that could follow.
	if got, err := e.Store.Acceptance(t.Context(), r.ID); got != nil || err != nil {
		t.Error(got, err)
	}
}

func TestNotAccepted(t *testing.T) {
	for name, c := range map[string]struct{ build, review, late, check, want string }{
		"check fails":          {build: "touch broken; git add .; git commit -qm x", want: "check tests failed: it is broken"},
		"ticket's check":       {check: "odd", want: "check odd is broken: exit 7"},
		"unknown check":        {check: "nope", want: `check nope could not run: unknown check "nope"`},
		"check hangs":          {check: "slow", want: "check slow is broken: stopped at its 200ms timeout"},
		"medium finding":       {review: `reply "$(finding medium a.go 1 1)"`, want: "medium finding 1: medium problem (a.go:1)"},
		"critical finding":     {review: `reply "$(finding low a.go 1 1),$(finding critical a.go null null)"`, want: "critical finding 2: critical problem (a.go)"},
		"invalid finding":      {review: `reply "$(finding low a.go 1 1),$(finding low gone.go 1 1)"`, want: "finding 2 is about something that isn't there"},
		"a commit afterwards":  {late: "echo 5 >>a.go; git commit -qam later", want: "reviewed commit"},
		"changes not in Git":   {late: "touch new", want: "the checkout has changes that aren't committed"},
		"check changes files":  {check: "dirties", want: "the checkout changed while Mola checked it"},
		"check commits":        {check: "commits", want: "the checkout changed while Mola checked it"},
		"mola.yaml":            {build: "echo '# x' >>mola.yaml; git commit -qam x", want: "changed since Mola loaded them: mola.yaml"},
		"mola.yaml commit":     {build: "echo '# x' >>mola.yaml; git commit -qam x", want: "the commits change control files: mola.yaml"},
		"another flow":         {build: "echo x >flows/x.txt; git add .; git commit -qm x", want: "control files: flows/x.txt"},
		"agent settings":       {build: "mkdir .claude; echo '{}' >.claude/settings.json; git add .; git commit -qm x", want: "control files: .claude/settings.json"},
		"changed and put back": {build: "echo x >.mcp.json; git add .; git commit -qm x; echo 4 >>a.go; git commit -qam y", want: "control files: .mcp.json"},
		"protected":            {build: "mkdir -p sub/ci; echo x >sub/ci/run; git add .; git commit -qm x", want: "protected files: sub/ci/run"},
		"protected and gone":   {build: "git rm -q keep; git commit -qm x", want: "protected files: keep"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, fl := commits(t, acceptedYAML+"  dirties: {run: touch new}\n  commits: {run: git commit -q --allow-empty -m x}\n", acceptedFlow)
			must(t, os.WriteFile(filepath.Join(e.Project.Dir, "keep"), []byte("x"), 0o644))
			gitT(t, e.Project.Dir, "add", ".")
			gitT(t, e.Project.Dir, "commit", "-qm", "keep")
			a := e.Project.Agents["a"]
			a.Protect = []string{"**/ci", "keep"}
			e.Project.Agents["a"] = a
			_, got := accepting(t, e, fl, work(c.build, c.review, c.late, c.check))
			if got.Accepted || !strings.Contains(strings.Join(got.Reasons, "\n"), c.want) {
				t.Errorf("%q, want %s", got.Reasons, c.want)
			}
		})
	}
}

// A check behind files that the work changed isn't run at all.
func TestChangedJudgeIsNotAsked(t *testing.T) {
	e, fl := commits(t, "checks: {tests: {run: 'touch \"$MOLA_RUN_DIR/ran\"'}}", acceptedFlow)
	r, a := accepting(t, e, fl, work("echo '# x' >>mola.yaml; git commit -qam x", "", "", ""))
	if _, err := os.Stat(filepath.Join(e.Project.Settings.StateDir, "runs", r.ID, "ran")); !os.IsNotExist(err) || a.Accepted || len(a.Checks) != 0 {
		t.Fatal(a, err)
	}
}

// Nor is work that rewrites the check itself, however the check names its
// script and wherever the work is.
func TestAcceptComparesScriptsFromTheWorkdir(t *testing.T) {
	const flow = "start: s\nsteps:\n  s: {shell: '{{ .Event.build }}', next: accept}\n  accept: {accept: {checks: [tests], workdir: '%s'}}\n"
	const change = "echo exit 0 >scripts/check.sh; git commit -qam x"
	const run = "cd scripts && sh check.sh"
	for _, c := range []struct {
		run    string
		inTree bool
	}{{run, false}, {run, true}, {`sh "$MOLA_WORKDIR/scripts/check.sh"`, true}} { // the last one says that the script is the work
		inTree, dir, build := c.inTree, ".", change
		if inTree {
			dir = filepath.Join(t.TempDir(), "tree")
			build = "git worktree add -qb work " + dir + "; cd " + dir + "; " + change
		}
		e, fl := scripted(t, reviewer, "checks: {tests: {run: '"+c.run+"'}}", strings.Replace(flow, "%s", dir, 1))
		must(t, os.Mkdir(filepath.Join(e.Project.Dir, "scripts"), 0o755))
		must(t, os.WriteFile(filepath.Join(e.Project.Dir, "scripts", "check.sh"), []byte("exit 1\n"), 0o644))
		p, err := config.Load(e.Project.Dir) // now that it is there
		must(t, err)
		e.Project, fl = p, p.Flows[fl.Name]
		must(t, os.WriteFile(filepath.Join(p.Dir, ".gitignore"), []byte(".mola/\n"), 0o644))
		gitT(t, p.Dir, "init", "-q", "-b", "main")
		gitT(t, p.Dir, "config", "user.name", "t")
		gitT(t, p.Dir, "config", "user.email", "t@t")
		gitT(t, p.Dir, "add", ".")
		gitT(t, p.Dir, "commit", "-qm", "all")
		_, a := accepting(t, e, fl, work(build, "", "", ""))
		if c.run == run && !strings.Contains(strings.Join(a.Reasons, " "), "control files: scripts/check.sh") || c.run != run && !a.Accepted {
			t.Errorf("%+v: %+v", c, a)
		}
	}
}

func TestIncompleteReviewIsNotAccepted(t *testing.T) {
	flow := strings.Replace(acceptedFlow, `    agent: a
    output: review`, `    parallel: {select: all, agent: a, branches: [{prompt: 'RUN: reply ""'}, {prompt: 'RUN: echo fine'}]}
    output: review`, 1)
	flow = strings.Replace(flow, `    prompt: "Look for bugs.\nRUN: {{ .Event.review }}"`+"\n", "", 1)
	e, fl := commits(t, acceptedYAML, flow)
	if _, a := accepting(t, e, fl, work("", "", "", "")); a.Accepted || !strings.Contains(a.Reasons[0], "gave no complete review") {
		t.Fatalf("%+v", a)
	}
	// Nor is work that no reviewer has seen.
	e, fl = commits(t, acceptedYAML, strings.Replace(acceptedFlow, "next: review}", "next: accept}", 1))
	if _, a := accepting(t, e, fl, work("", "", "", "")); a.Accepted || a.Reasons[0] != "review step review has not run" {
		t.Fatalf("%+v", a)
	}
}

func TestReviewBaseNeedsCommits(t *testing.T) {
	for name, c := range map[string]struct{ build, base, want string }{
		"nothing done":   {"true", "", "there is nothing to review"},
		"not committed":  {"echo 4 >>a.go", "", "has changes that aren't committed"},
		"new file":       {"git commit -q --allow-empty -m x; touch new", "", "has changes that aren't committed"},
		"unknown base":   {"", "nope", `has no commit or branch "nope"`},
		"a flag":         {"", "--output=x", `has no commit or branch "--output=x"`},
		"empty":          {"", "{{ .Steps.begin.Agent }}", "review_base is empty"},
		"another origin": {"git checkout -q --orphan new; git commit -qm x", "main", "have no history in common"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			flow := acceptedFlow
			if c.base != "" {
				flow = strings.Replace(flow, "{{ .Steps.begin.Output }}", c.base, 1)
			}
			e, fl := commits(t, acceptedYAML, flow)
			r, _ := runFlow(t, e, fl, work(c.build, "", "", ""))
			if r.Status != store.StatusFailed || !strings.Contains(r.Error, c.want) {
				t.Fatal(r.Status, r.Error)
			}
			if calls, err := e.Store.Invocations(t.Context(), r.ID); err != nil || len(calls) != 0 {
				t.Error("a reviewer was asked", calls, err)
			}
		})
	}
}

// What appears after Mola wrote the diff was reviewed by nobody.
func TestReviewIsOfWhatMolaWrote(t *testing.T) {
	for hook, want := range map[string]string{
		"echo 5 >>a.go; git commit -qam format": "after Mola wrote the diff, so the reviewer would not see all of it",
		"touch new":                             "got changes that aren't committed",
	} {
		e, fl := commits(t, acceptedYAML, strings.Replace(acceptedFlow, "    review_base:", "    before: [{name: format, run: '"+hook+"'}]\n    review_base:", 1))
		r, _ := runFlow(t, e, fl, work("", "", "", ""))
		if r.Status != store.StatusFailed || !strings.Contains(r.Error, want) {
			t.Error(hook, r.Status, r.Error)
		}
		if calls, err := e.Store.Invocations(t.Context(), r.ID); err != nil || len(calls) != 0 {
			t.Error("the reviewer was asked", calls, err)
		}
	}
}

// A branch as the base means where the work left it, whatever came to it since,
// and Git's config and attributes can't hide a part of the change.
func TestReviewBaseIsTheMergeBase(t *testing.T) {
	e, fl := commits(t, acceptedYAML, strings.Replace(acceptedFlow, "{{ .Steps.begin.Output }}", "main", 1))
	dir := e.Project.Dir
	gitT(t, dir, "config", "diff.noprefix", "true")
	gitT(t, dir, "config", "diff.external", "false")
	gitT(t, dir, "config", "color.ui", "always")
	gitT(t, dir, "checkout", "-qb", "work")
	r, a := accepting(t, e, fl, work("echo '*.go -diff' >.gitattributes; echo 4 >>a.go; git add .; git commit -qm x; git checkout -q main; echo theirs >b.go; git add .; git commit -qm theirs; git checkout -q work", "", "", ""))
	diff := read(t, e.Project.Settings.StateDir, "runs", r.ID, "003-review.diff")
	if !a.Accepted || strings.Contains(diff, "theirs") || !strings.Contains(diff, "+++ b/a.go") || !strings.Contains(diff, "\n+4\n") {
		t.Fatalf("%+v\n%s", a, diff)
	}
}

// A review of the last commit says nothing about the ones before.
func TestReviewMustCoverTheRun(t *testing.T) {
	flow := strings.Replace(acceptedFlow, "{{ .Steps.begin.Output }}", "{{ .Event.base }}", 1)
	e, fl := commits(t, acceptedYAML, flow)
	ev := work("echo '{}' >.mcp.json; git add .; git commit -qm first; echo 4 >>a.go; git commit -qam second", "", "", "")
	ev["base"] = "HEAD~1"
	_, a := accepting(t, e, fl, ev)
	if reasons := strings.Join(a.Reasons, "\n"); a.Accepted || !strings.Contains(reasons, "the review covers only the commits since") || !strings.Contains(reasons, "control files: .mcp.json") {
		t.Fatalf("%+v", a)
	}
	// One that covers more than the run is fine.
	ev = work("", "", "", "")
	ev["base"] = "HEAD~2"
	if _, a := accepting(t, e, fl, ev); !a.Accepted {
		t.Fatalf("%+v", a)
	}
}

func TestNothingCommittedIsNotAccepted(t *testing.T) {
	tree := filepath.Join(t.TempDir(), "tree")
	e, fl := commits(t, acceptedYAML, "start: s\nsteps:\n  s: {shell: '{{ .Event.build }}', next: accept}\n  accept: {accept: {checks: [tests]}}\n")
	for _, build := range []string{"true", "git worktree add -qb work " + tree + "; cd " + tree + "; echo 4 >>a.go; git commit -qam x"} {
		if _, a := accepting(t, e, fl, work(build, "", "", "")); a.Accepted || len(a.Checks) != 0 || !strings.Contains(a.Reasons[0], "the run committed nothing in "+e.Project.Dir) {
			t.Fatalf("%+v", a)
		}
	}
}

// The commits that the review covers can be from before the run.
func TestReviewOfOlderCommitsIsNotAccepted(t *testing.T) {
	flow := strings.Replace(acceptedFlow, "{{ .Steps.begin.Output }}", "{{ .Event.base }}", 1)
	e, fl := commits(t, acceptedYAML, flow)
	must(t, os.WriteFile(filepath.Join(e.Project.Dir, "owner.go"), []byte("1\n"), 0o644))
	gitT(t, e.Project.Dir, "add", ".")
	gitT(t, e.Project.Dir, "commit", "-qm", "by the owner")
	ev := work("true", "", "", "")
	ev["base"] = "HEAD~1"
	if _, a := accepting(t, e, fl, ev); a.Accepted || !strings.Contains(strings.Join(a.Reasons, "\n"), "the run committed nothing in "+e.Project.Dir) {
		t.Fatalf("%+v", a)
	}
}

// An earlier run's commits wait in a worktree until the owner merges them. A run
// that finds them there and adds none has done nothing for its own ticket.
func TestCommitsOfAnEarlierRunAreNotAccepted(t *testing.T) {
	tree := filepath.Join(t.TempDir(), "tree")
	flow := strings.NewReplacer("'{{ .Steps.begin.Output }}'", "main", "output: review\n", "output: review\n    workdir: '"+tree+"'\n",
		"{checks: [tests],", "{workdir: '"+tree+"', checks: [tests],").Replace(acceptedFlow)
	e, fl := commits(t, acceptedYAML, flow)
	in := "cd " + tree + "; "
	for i, c := range []struct {
		build string
		want  bool
	}{
		{"git worktree add -qb work " + tree + "; " + in + "echo 4 >>a.go; git commit -qam first", true},
		{"true", false},
		{in + "git checkout -q --detach", false},
		{in + "git checkout -q -b other", false},
		{in + "git branch -qf work main; echo 5 >>a.go; git commit -qam second", true},
	} {
		_, a := accepting(t, e, fl, work(c.build, "", "", ""))
		if a.Accepted != c.want || !c.want && !strings.Contains(a.Reasons[0], "the run committed nothing in "+tree) {
			t.Fatalf("%d: %+v", i, a)
		}
	}
	// A commit that only a detached worktree has is as old.
	gitT(t, tree, "checkout", "-q", "--detach")
	gitT(t, tree, "branch", "-qD", "other")
	if _, a := accepting(t, e, fl, work("true", "", "", "")); a.Accepted {
		t.Fatalf("%+v", a)
	}
}

// A check can pass because of an edit in a submodule that Git is told to ignore.
func TestIgnoredSubmoduleChangeIsNotAccepted(t *testing.T) {
	e, fl := commits(t, acceptedYAML, acceptedFlow)
	dir := e.Project.Dir
	gitT(t, dir, "init", "-q", "sub")
	must(t, os.WriteFile(filepath.Join(dir, "sub", "f"), []byte("x\n"), 0o644))
	gitT(t, filepath.Join(dir, "sub"), "add", ".")
	gitT(t, filepath.Join(dir, "sub"), "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "sub")
	gitT(t, dir, "add", "sub")
	gitT(t, dir, "commit", "-qm", "sub")
	gitT(t, dir, "config", "diff.ignoreSubmodules", "dirty")
	if _, a := accepting(t, e, fl, work("", "", "echo fixed >sub/f", "")); a.Accepted || a.Reasons[0] != "the checkout has changes that aren't committed" {
		t.Fatalf("%+v", a)
	}
}

func TestAcceptWorkdir(t *testing.T) {
	const noReview = "start: s\nsteps:\n  s: {shell: '{{ .Event.build }}', next: accept}\n  accept: {accept: {checks: [tests], workdir: '%s'}}\n"
	flow := func(dir string) string { return strings.Replace(noReview, "%s", dir, 1) }
	for name, c := range map[string]struct{ dir, want string }{
		"empty":              {"{{ .Steps.s.WinnerWorkdir }}", "gave an empty path"},
		"outside Git":        {os.TempDir(), "accept needs a Git checkout"},
		"another repository": {gitRepo(t), "only in the project's own repository"},
	} {
		e, fl := commits(t, acceptedYAML, flow(c.dir))
		if r, _ := runFlow(t, e, fl, work("", "", "", "")); r.Status != store.StatusFailed || !strings.Contains(r.Error, c.want) {
			t.Errorf("%s: %s %s", name, r.Status, r.Error)
		}
	}
	// In a worktree, the checks run there, and the commits are the run's own.
	tree := filepath.Join(t.TempDir(), "tree")
	e, fl := commits(t, acceptedYAML, flow(tree))
	add := "git worktree add -qb work " + tree + "; cd " + tree + "; "
	if _, a := accepting(t, e, fl, work(add+"touch broken; git add .; git commit -qm x", "", "", "own")); a.Accepted || len(a.Reasons) != 1 || !strings.Contains(a.Reasons[0], "it is broken") {
		t.Fatalf("%+v", a)
	}
	if _, a := accepting(t, e, fl, work("cd "+tree+"; git rm -q broken; echo x >>flows/f.yaml; git add .; git commit -qm x", "", "", "")); a.Accepted || !strings.Contains(a.Reasons[0], "control files: flows/f.yaml") {
		t.Fatalf("%+v", a)
	}
	gitT(t, tree, "reset", "-q", "--hard", "main")
	if _, a := accepting(t, e, fl, work("cd "+tree+"; echo 4 >>a.go; git commit -qam x", "", "", "")); !a.Accepted || !strings.Contains(a.Left, "merge commit") {
		t.Fatalf("%+v", a)
	}
}

type settler struct {
	e     *Engine
	calls []string
	why   string // the work must stay here
	file  string // or, once this is there, because the ticket changed
}

func (s *settler) Deliverable(context.Context, string, string) (string, error) {
	if _, err := os.Stat(s.file); err == nil {
		return "it changed after the claim", nil
	}
	return s.why, nil
}

// Settle notes how the run stood when it was asked.
func (s *settler) Settle(ctx context.Context) error {
	pending, err := s.e.Store.PendingAcceptances(ctx)
	if err != nil {
		return err
	}
	for _, a := range pending {
		r, err := s.e.Store.LookupRun(ctx, a.RunID)
		if err != nil {
			return err
		}
		s.calls = append(s.calls, a.Ticket+" "+r.Status)
	}
	return errors.New("this must not fail the run")
}

func TestAcceptanceIsRecordedAfterTheRun(t *testing.T) {
	const ticketFlow = "trigger: {type: ticket}\nlimits: {objective_fields: [issue], max_objective_runs: 9}\n"
	e, fl := commits(t, acceptedYAML+"routes: [{match: {}, flow: f}]\n", ticketFlow+acceptedFlow)
	s := &settler{e: e}
	e.Settler = s
	if _, a := accepting(t, e, fl, work("", `reply "$(finding high a.go 1 1)"`, "", "")); a.Accepted || len(s.calls) != 0 || !strings.Contains(a.Left, "Ticket t-1 waits for you") {
		t.Fatal(a, s.calls)
	}
	r, a := accepting(t, e, fl, work("", "", "", ""))
	if !a.Accepted || strings.Join(s.calls, ",") != "t-1 "+store.StatusSucceeded {
		t.Fatal(a, s.calls)
	}
	got, err := e.Store.Acceptance(t.Context(), r.ID)
	must(t, err)
	if got == nil || got.Commit != a.Commit || got.ProjectHead != a.Commit || !got.Reviewed || got.State != store.AcceptancePending {
		t.Fatalf("%+v", got)
	}
	// Without the setting nothing is Mola's to do.
	if a.Left != "Please accept the work of ticket t-1." {
		t.Error(a.Left)
	}
}

func TestStoppedWhileChecking(t *testing.T) {
	e, fl := commits(t, "checks: {tests: {run: 'touch \"$MOLA_RUN_DIR/ran\"; sleep 30'}}", acceptedFlow)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go waitFor(ctx, filepath.Join(e.Project.Settings.StateDir, "runs", "*", "ran"), cancel)
	r, err := e.Run(ctx, fl, eventOf(work("", "", "", "")))
	if err != nil || r.Status != store.StatusFailed {
		t.Fatal(r, err)
	}
}

func eventOf(data map[string]any) event.Event { return event.Event{ID: "e", Data: data} }

// waitFor calls do once a file is there.
func waitFor(ctx context.Context, pattern string, do func()) {
	for ctx.Err() == nil {
		if found, _ := filepath.Glob(pattern); len(found) > 0 {
			do()
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}
