package engine

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
)

// setupProject is like setup but takes the mola.yaml too.
func setupProject(t *testing.T, molaYAML, flowYAML string) (*Engine, *config.Flow) {
	t.Helper()
	dir := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(dir, "flows"), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "mola.yaml"), []byte(molaYAML), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "flows", "f.yaml"), []byte(flowYAML), 0o644))
	p, err := config.Load(dir)
	must(t, err)
	st, err := store.Open(filepath.Join(p.Settings.StateDir, "mola.db"))
	must(t, err)
	t.Cleanup(func() { st.Close() })
	return &Engine{Project: p, Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, p.Flows["f"]
}

func wantSucceeded(t *testing.T, r *store.Run) {
	t.Helper()
	if r.Status != store.StatusSucceeded {
		t.Fatalf("status=%s err=%s", r.Status, r.Error)
	}
}

func TestParallelBestOfN(t *testing.T) {
	e, fl := setup(t, `
steps:
  attempts:
    parallel:
      count: 3
      agent: dry
      prompt: 'branch {{ .Branch.Index }} of {{ .Flow }}'
      select: best
      score: echo $MOLA_BRANCH_INDEX
    next: check
  check:
    gate: test "{{ .Steps.attempts.Winner }} {{ .Steps.attempts.Output }} {{ len .Steps.attempts.Branches }} {{ .Steps.attempts.Score }}" = "2 branch 2 of f 3 2"
    then: done
    else: fail
`)
	r, steps := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	if steps[0].Output != "branch 2 of f" || steps[0].Score == nil || *steps[0].Score != 2 || steps[0].CostUSD != 0 {
		t.Fatalf("unexpected step record: %+v", steps[0])
	}
	for i := range 3 {
		b, err := os.ReadFile(filepath.Join(e.Project.Settings.StateDir, "runs", r.ID, "001-attempts-b"+string(rune('0'+i))+".out"))
		must(t, err)
		if !strings.HasPrefix(string(b), "branch ") {
			t.Fatalf("branch %d output file: %q", i, b)
		}
	}
}

func TestParallelMinimizeAndAll(t *testing.T) {
	e, fl := setup(t, `
steps:
  best:
    parallel:
      count: 3
      agent: dry
      prompt: 'b{{ .Branch.Index }}'
      select: best
      minimize: true
      score: 'cat "$MOLA_BRANCH_OUTPUT_FILE" >/dev/null && echo "{\"score\": $((5 - MOLA_BRANCH_INDEX))}"'
    next: all
  all:
    parallel:
      branches:
        - {prompt: '{"x": 1}'}
        - {}
      agent: dry
      prompt: plain
    output: json
    next: check
  check:
    gate: test "{{ .Steps.best.Output }} {{ .Steps.all.Winner }} {{ (index .Steps.all.JSON 1).output }}" = "b2 -1 plain"
    then: done
    else: fail
`)
	r, steps := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	var arr []BranchResult
	must(t, json.Unmarshal([]byte(steps[1].Output), &arr))
	if len(arr) != 2 || arr[0].Output != `{"x": 1}` || arr[1].Agent != "dry" {
		t.Fatalf("all output: %s", steps[1].Output)
	}
}

const twoAgents = "agents:\n  dry: {harness: echo}\n  dry2: {harness: echo}\n"

func TestParallelVote(t *testing.T) {
	e, fl := setupProject(t, twoAgents, `
steps:
  classify:
    parallel:
      branches:
        - {agent: dry, prompt: 'no'}
        - {agent: dry2, prompt: '{"label": "bug", "n": 1}'}
        - {agent: dry, prompt: ' { "n": 1, "label":"bug" } '}
      select: vote
    output: json
    next: check
  check:
    gate: test "{{ .Steps.classify.Winner }} {{ .Steps.classify.JSON.label }} {{ (index .Steps.classify.Branches 1).Agent }}" = "1 bug dry2"
    then: done
    else: fail
`)
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
}

func TestParallelJudge(t *testing.T) {
	e, fl := setupProject(t, twoAgents+"  judge: {harness: echo}\n", `
steps:
  attempts:
    parallel:
      branches: [{agent: dry}, {agent: dry2}, {}]
      agent: dry
      prompt: 'answer from {{ .Branch.Agent }} n{{ .Branch.Index }}'
      select: judge
      judge: judge
      judge_prompt: '{{ range .Candidates }}{{ end }}{"winner": 1}'
    next: check
  check:
    gate: test "{{ .Steps.attempts.Winner }}|{{ .Steps.attempts.Output }}" = "1|answer from dry2 n1"
    then: done
    else: fail
`)
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
}

func TestParallelAllBranchesFail(t *testing.T) {
	e, fl := setupProject(t, `
agents:
  bad: {harness: boom}
harnesses:
  boom: {command: [sh, -c, "cat >/dev/null; echo nope >&2; exit 1"]}
`, `
steps:
  attempts:
    parallel: {count: 2, agent: bad, prompt: x, select: vote}
`)
	r, steps := runFlow(t, e, fl, nil)
	if r.Status != store.StatusFailed || len(steps) != 1 || steps[0].Status != "error" ||
		!strings.Contains(steps[0].Error, "all 2 parallel branches failed") {
		t.Fatalf("status=%s err=%s steps=%+v", r.Status, r.Error, steps)
	}
	cs, err := e.Store.RunCandidates(t.Context(), r.ID)
	must(t, err)
	if len(cs) != 2 || cs[0].Error == "" || cs[1].Error == "" || cs[0].Winner || cs[1].Winner {
		t.Fatalf("failed candidates: %+v", cs)
	}
}

func TestParallelVoteFields(t *testing.T) {
	e, fl := setupProject(t, twoAgents, `
steps:
  triage:
    parallel:
      branches:
        - {agent: dry, prompt: '{"effort": "easy", "scope": "narrow"}'}
        - {agent: dry, prompt: 'Sure: {"effort": " Easy", "scope": "broad"}'}
        - {agent: dry2, prompt: '{"effort": "hard", "scope": "narrow"}'}
      select: vote
      vote_fields: [effort, scope]
      quorum: 2
    output: json
    next: check
  check:
    gate: test '{{ .Steps.triage.Winner }} {{ .Steps.triage.JSON.effort }} {{ .Steps.triage.JSON.scope }} {{ .Steps.triage.Votes.effort.Count }}/{{ .Steps.triage.Votes.effort.Total }} {{ printf "%.2f" .Steps.triage.Agreement }}' = '0 easy narrow 2/3 0.67'
    then: done
    else: fail
`)
	r, steps := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	if steps[0].Output != `{"effort":"easy","scope":"narrow"}` {
		t.Fatalf("verdict: %s", steps[0].Output)
	}
}

func TestParallelVoteFieldsNoUnanimousBranch(t *testing.T) {
	e, fl := setupProject(t, twoAgents, `
steps:
  triage:
    parallel:
      branches:
        - {prompt: '{"a": 1, "b": 3}'}
        - {prompt: '{"a": 1}'}
        - {prompt: '{"b": 2}'}
        - {prompt: 'not json'}
        - {prompt: '{"b": 2}'}
      agent: dry
      select: vote
      vote_fields: [a, b]
    next: check
  check:
    gate: test '{{ .Steps.triage.Winner }} {{ .Steps.triage.Output }} {{ .Steps.triage.Agreement }}' = '-1 {"a":1,"b":2} 0.4'
    then: done
    else: fail
`)
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
}

func TestParallelQuorum(t *testing.T) {
	const branches = `
      branches:
        - {prompt: '{"effort": "easy"}'}
        - {prompt: '{"effort": "hard"}'}
        - {prompt: 'unsure'}
      agent: dry
      select: vote
      quorum: 2
`
	// A split council takes else when there is one.
	e, fl := setupProject(t, twoAgents, `
steps:
  triage:
    parallel:`+branches+`      vote_fields: [effort]
    next: fail
    else: escalate
  escalate:
    gate: test '{{ .Steps.triage.Votes.effort.Count }} {{ .Steps.triage.JSON }}' = '1 <no value>'
    then: done
    else: fail
`)
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)

	// Without else, a missed quorum fails the step; whole-output votes count too.
	e, fl = setupProject(t, twoAgents, `
steps:
  triage:
    parallel:`+branches)
	r, steps := runFlow(t, e, fl, nil)
	if r.Status != store.StatusFailed || !strings.Contains(steps[0].Error, "quorum 2 not met: 1 of 3 branches agree") {
		t.Fatalf("status=%s err=%s", r.Status, steps[0].Error)
	}
}

// voteStep is a vote over replies given by the dry agent, with extra parallel
// keys and step keys as YAML lines.
func voteStep(replies []string, parallel, step string) string {
	s := "steps:\n  v:\n    parallel:\n      agent: dry\n      select: vote\n      branches:\n"
	for _, r := range replies {
		b, _ := json.Marshal(r) // a JSON string is a YAML string
		s += "        - {prompt: " + string(b) + "}\n"
	}
	for _, line := range strings.Split(parallel, "\n") {
		s += "      " + line + "\n"
	}
	for _, line := range strings.Split(step, "\n") {
		s += "    " + line + "\n"
	}
	return s
}

// Whichever reply comes first, a split takes else: the output is every reply,
// so output: json can't fail on one that isn't JSON.
func TestParallelQuorumMissWithJSONOutput(t *testing.T) {
	for _, replies := range [][]string{
		{"plain text", `{"a": 1}`, `{"a": 2}`},
		{`{"a": 1}`, "plain text", `{"a": 2}`},
	} {
		e, fl := setup(t, voteStep(replies, "quorum: 2", "output: json\nnext: fail\nelse: esc")+`
  esc:
    gate: |
      test '{{ .Steps.v.Winner }} {{ len .Steps.v.JSON }} {{ (index .Steps.v.JSON 2).output }}' = '-1 3 {"a": 2}'
    then: done
    else: fail
`)
		r, _ := runFlow(t, e, fl, nil)
		wantSucceeded(t, r)
	}
}

func TestParallelQuorumMissPaysNoWinner(t *testing.T) {
	replies := []string{`{"e": "x"}`, `{"e": "y"}`, `{"e": "z"}`}
	for _, parallel := range []string{"quorum: 2", "quorum: 2\nvote_fields: [e]"} {
		for _, step := range []string{"else: done", "next: done"} {
			flow := strings.Replace(voteStep(replies, parallel, step), "agent: dry", "agent: p", 1)
			e, fl := setupPool(t, "{pool: [a, b], reward: winner}", flow)
			r, _ := runFlow(t, e, fl, nil)
			if missed := step == "next: done"; missed != (r.Status == store.StatusFailed) {
				t.Fatalf("%s %s: status=%s err=%s", parallel, step, r.Status, r.Error)
			}
			cs, err := e.Store.RunCandidates(t.Context(), r.ID)
			must(t, err)
			ps := pulls(t, e, r.ID)
			if len(cs) != 3 || len(ps) != 3 {
				t.Fatalf("%d candidates, %d pulls", len(cs), len(ps))
			}
			for i := range 3 {
				if cs[i].Winner {
					t.Errorf("%s %s: candidate %d won a rejected vote", parallel, step, i)
				}
				if ps[i].Reward == nil || *ps[i].Reward != 0 {
					t.Errorf("%s %s: pull %d was rewarded: %+v", parallel, step, i, ps[i])
				}
			}
		}
	}
}

func TestParallelQuorumMissKeepsWorktrees(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	repo := t.TempDir()
	gitT(t, repo, "init", "-q")
	must(t, os.WriteFile(filepath.Join(repo, "README"), []byte("hi\n"), 0o644))
	gitT(t, repo, "add", ".")
	gitT(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init")
	for _, step := range []string{"else: check", "next: check"} {
		e, fl := setup(t, voteStep([]string{"x", "y", "z"}, "quorum: 2\nworktree: true\nworkdir: "+repo, step)+`
  check:
    gate: test '{{ .Steps.v.Winner }}{{ .Steps.v.WinnerWorkdir }}{{ .Steps.v.WinnerBranch }}' = -1
    then: done
    else: fail
`)
		r, _ := runFlow(t, e, fl, nil)
		if step == "else: check" && r.Status != store.StatusSucceeded {
			t.Errorf("rejected vote still names a winner: %s", r.Error)
		}
		for _, dir := range []string{"v-0", "v-1", "v-2"} {
			if _, err := os.Stat(filepath.Join(e.Project.Settings.StateDir, "runs", r.ID, "worktrees", dir)); err != nil {
				t.Errorf("%s: %v", step, err)
			}
		}
	}
}

// A step meant for the winner's worktree must not work in the owner's checkout.
func TestEmptyWorkdirFailsTheStep(t *testing.T) {
	const dir = "workdir: '{{ .Steps.v.WinnerWorkdir }}'"
	for _, c := range []struct{ vote, next, want string }{
		{"quorum: 2", "{agent: sh, prompt: x, " + dir + "}", "x"},
		{"quorum: 2", "{agent: there, prompt: x}", "x"},
		{"quorum: 2", "{agent: pool, prompt: x}", "x"},
		{"quorum: 2", "{parallel: {agent: sh, prompt: x, count: 2, " + dir + "}}", "x"},
		// The first branch has a directory, but starts nothing either.
		{"quorum: 2", "{parallel: {agent: sh, prompt: x, branches: [{workdir: .}, {" + dir + "}]}}", "x"},
		{"quorum: 2", "{agent: sh, prompt: x}", ""},
		{"quorum: 1", "{agent: sh, prompt: x, " + dir + "}", ""},
	} {
		e, fl := setupProject(t, `
harnesses: {touch: {command: [sh, -c, "touch ran"]}}
agents:
  dry: {harness: echo}
  sh: {harness: touch}
  there: {harness: touch, `+dir+`}
  pool: {pool: [there]}
`, voteStep([]string{"x", "y"}, c.vote, "next: x\nelse: x")+"  x: "+c.next+"\n")
		r, _ := runFlow(t, e, fl, nil)
		_, err := os.Stat(filepath.Join(e.Project.Dir, "ran"))
		if c.want == "" {
			wantSucceeded(t, r)
			if err != nil {
				t.Errorf("%s: %v", c.next, err)
			}
			continue
		}
		if err == nil || r.Status != store.StatusFailed || !strings.Contains(r.Error, "step x: workdir: the template \"{{ .Steps.v.WinnerWorkdir }}\" gave an empty path") {
			t.Errorf("%s: %s %q, ran: %v", c.next, r.Status, r.Error, err == nil)
		}
	}
}

// A null field abstains, like a missing one. With nothing but abstentions the
// step fails even without a quorum, and says so.
func TestParallelVoteFieldsNull(t *testing.T) {
	e, fl := setup(t, voteStep([]string{`{"e": null}`, `{"e": null}`, `{"e": "easy"}`}, "vote_fields: [e]\nquorum: 1", "output: json\nnext: check\nelse: fail")+`
  check:
    gate: test '{{ .Steps.v.Winner }} {{ .Steps.v.JSON.e }} {{ .Steps.v.Votes.e.Count }}/{{ .Steps.v.Votes.e.Total }}' = '2 easy 1/3'
    then: done
    else: fail
`)
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)

	for parallel, want := range map[string]string{
		"vote_fields: [e]":            "step v: no branch gave a value for e",
		"vote_fields: [e]\nquorum: 2": "step v: quorum 2 not met: no branch gave a value for e",
	} {
		e, fl := setup(t, voteStep([]string{`{"e": null}`, "{}", "x"}, parallel, "next: done"))
		r, _ := runFlow(t, e, fl, nil)
		if r.Status != store.StatusFailed || r.Error != want {
			t.Errorf("status=%s err=%q, want %q", r.Status, r.Error, want)
		}
	}
}

// Votes ignore case and outer space, but gates compare exactly, so the verdict
// is the spelling most of the winning branches used.
func TestVoteFieldsSpelling(t *testing.T) {
	for _, c := range []struct {
		values []string
		want   any
	}{
		{[]string{`" EASY "`, `"easy"`, `"easy"`}, "easy"},
		{[]string{`" Easy "`, `"easy"`, `"hard"`}, "Easy"},
		{[]string{`"hard"`, `"easy"`, `" Easy"`, `"Easy "`}, "Easy"},
		{[]string{`["A "]`, `["a"]`, `["A "]`}, []any{"A "}},
		{[]string{`" "`, `""`, `1`}, ""},
	} {
		var ok []BranchResult
		for i, v := range c.values {
			ok = append(ok, BranchResult{Index: i, Output: `{"e": ` + v + `}`})
		}
		_, verdict, votes, _ := voteFields(ok, []string{"e"}, 0)
		if !reflect.DeepEqual(verdict["e"], c.want) || !reflect.DeepEqual(votes["e"].Value, c.want) {
			t.Errorf("%v: got %q (vote %q), want %q", c.values, verdict["e"], votes["e"].Value, c.want)
		}
	}
}

// With output: json, a fence or prose around the same JSON isn't a different
// answer. Without it, replies are compared as text.
func TestParallelVoteWrappedJSON(t *testing.T) {
	replies := []string{"none", "```json\n{\"e\": \"easy\", \"n\": 1}\n```", `Sure: {"n": 1, "e": "easy"}`, `{"e":"easy","n":1}`}
	check := `
  check:
    gate: test '{{ .Steps.v.Winner }} {{ .Steps.v.JSON.e }} {{ .Steps.v.Agreement }}' = '1 easy 0.75'
    then: done
    else: fail
`
	e, fl := setup(t, voteStep(replies, "quorum: 3", "output: json\nnext: check")+check)
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)

	e, fl = setup(t, voteStep(replies, "quorum: 3", "next: done"))
	r, _ = runFlow(t, e, fl, nil)
	if want := "quorum 3 not met: 1 of 4 branches agree"; !strings.Contains(r.Error, want) {
		t.Fatalf("err=%q, want %q", r.Error, want)
	}
}

func TestParallelPartialFailure(t *testing.T) {
	e, fl := setupProject(t, `
agents:
  dry: {harness: echo}
  flaky: {harness: flaky}
harnesses:
  flaky: {command: [sh, -c, "cat >/dev/null; [ $MOLA_BRANCH_INDEX = 0 ] && exit 1; echo ok-$MOLA_BRANCH_INDEX"]}
`, `
steps:
  attempts:
    parallel: {count: 3, agent: flaky, prompt: x, select: vote}
    next: check
  check:
    gate: test "{{ .Steps.attempts.Winner }}" = 1 -a -n "{{ (index .Steps.attempts.Branches 0).Error }}"
    then: done
    else: fail
`)
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
}

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func TestParallelWorktrees(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	repo := t.TempDir()
	gitT(t, repo, "init", "-q")
	must(t, os.WriteFile(filepath.Join(repo, "README"), []byte("hi\n"), 0o644))
	gitT(t, repo, "add", ".")
	gitT(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init")

	e, fl := setupProject(t, `
agents:
  sh: {harness: sh}
harnesses:
  sh: {command: [sh, -c, "cat > /dev/null; if test $MOLA_BRANCH_INDEX != 0; then echo hi > out-$MOLA_BRANCH_INDEX.txt; fi; echo ok"]}
`, `
steps:
  attempts:
    parallel:
      count: 3
      agent: sh
      prompt: go
      workdir: `+repo+`
      worktree: true
      select: best
      score: 'test -f README && echo $MOLA_BRANCH_INDEX'
    next: check
  check:
    gate: test -f "{{ .Steps.attempts.WinnerWorkdir }}/out-2.txt" -a "{{ .Steps.attempts.WinnerBranch }}" = "mola/{{ .RunID }}/attempts-2"
    then: done
    else: fail
`)
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	wt := filepath.Join(e.Project.Settings.StateDir, "runs", r.ID, "worktrees")
	if _, err := os.Stat(filepath.Join(wt, "attempts-2", "out-2.txt")); err != nil {
		t.Fatalf("winner worktree missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt, "attempts-0")); !os.IsNotExist(err) {
		t.Fatalf("clean loser not removed: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(wt, "attempts-1", "out-1.txt")); err != nil || string(data) != "hi\n" {
		t.Fatalf("lost uncommitted edits: %q %v", data, err)
	}
	cs, err := e.Store.RunCandidates(t.Context(), r.ID)
	must(t, err)
	base := strings.TrimSpace(gitT(t, repo, "rev-parse", "HEAD"))
	if len(cs) != 3 || cs[0].State != "clean" || cs[1].State != "dirty" || cs[2].State != "dirty" {
		t.Fatalf("unexpected checkout states: %+v", cs)
	}
	for i, c := range cs {
		if c.Winner != (i == 2) || c.Index != i || c.Base != base || c.Head != base || c.Harness != "sh" || c.Backend != "git" || c.Score == nil || *c.Score != float64(i) {
			t.Fatalf("bad candidate %d: %+v", i, c)
		}
	}
	branches := gitT(t, repo, "branch", "--list", "mola/*")
	for i := range 3 {
		if !strings.Contains(branches, "mola/"+r.ID+"/attempts-"+string(rune('0'+i))) {
			t.Fatalf("branch %d missing from:\n%s", i, branches)
		}
	}
	if _, err := os.Stat(filepath.Join(repo, "out-1.txt")); !os.IsNotExist(err) {
		t.Fatalf("branch wrote into the main checkout")
	}
}

func TestCandidateVisits(t *testing.T) {
	e, fl := setup(t, `
steps:
  attempt:
    parallel: {count: 2, agent: dry, prompt: 'visit {{ .Steps.attempt.Visits }}', select: all}
    next: again
  again:
    gate: 'test {{ .Steps.attempt.Visits }} -lt 2'
    then: attempt
    else: done
`)
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	cs, err := e.Store.RunCandidates(t.Context(), r.ID)
	must(t, err)
	if len(cs) != 4 || cs[0].Seq != 1 || cs[2].Seq != 3 || cs[2].Step != "attempt" || cs[2].Output != "visit 2" || cs[2].Winner || cs[2].Score != nil {
		t.Fatalf("unexpected candidates: %+v", cs)
	}
}

func TestParallelValidation(t *testing.T) {
	for name, steps := range map[string]string{
		"experiment without patch":    "a: {parallel: {agent: dry, prompt: x, count: 2, experiment: demo, verify: 'true', select: best, score: 'echo 1'}}",
		"experiment without verifier": "a: {parallel: {agent: dry, prompt: x, count: 2, experiment: demo, worktree: true, checkpoint: tracked, select: best, score: 'echo 1'}}",
		"verify without experiment":   "a: {parallel: {agent: dry, prompt: x, count: 2, verify: 'false'}}",
		"checkpoint without worktree": "a: {parallel: {agent: dry, prompt: hi, count: 2, checkpoint: tracked}}",
		"unknown checkpoint":          "a: {parallel: {agent: dry, prompt: hi, count: 2, worktree: true, checkpoint: everything}}",
		"step agent":                  "a: {agent: dry, parallel: {count: 2, agent: dry, prompt: x}}",
		"no branches":                 "a: {parallel: {agent: dry, prompt: x}}",
		"no agent":                    "a: {parallel: {count: 2, prompt: x}}",
		"unknown agent":               "a: {parallel: {count: 1, agent: nope, prompt: x}}",
		"no prompt":                   "a: {parallel: {count: 1, agent: dry}}",
		"best no score":               "a: {parallel: {count: 1, agent: dry, prompt: x, select: best}}",
		"judge none":                  "a: {parallel: {count: 1, agent: dry, prompt: x, select: judge}}",
		"bad select":                  "a: {parallel: {count: 1, agent: dry, prompt: x, select: max}}",
		"count < list":                "a: {parallel: {count: 1, branches: [{}, {}], agent: dry, prompt: x}}",
	} {
		dir := t.TempDir()
		must(t, os.MkdirAll(filepath.Join(dir, "flows"), 0o755))
		must(t, os.WriteFile(filepath.Join(dir, "mola.yaml"), []byte("agents:\n  dry: {harness: echo}\n"), 0o644))
		must(t, os.WriteFile(filepath.Join(dir, "flows", "f.yaml"), []byte("steps:\n  "+steps+"\n"), 0o644))
		if _, err := config.Load(dir); err == nil {
			t.Errorf("%s: expected a validation error", name)
		} else {
			t.Logf("%s: %v", name, err)
		}
	}
}

func TestParallelCostSummed(t *testing.T) {
	// A fake claude CLI that reports $0.25 per call and answers {"winner": 0}.
	bin := t.TempDir()
	must(t, os.WriteFile(filepath.Join(bin, "claude"),
		[]byte("#!/bin/sh\ncat >/dev/null\necho '{\"result\": \"{\\\"winner\\\": 0}\", \"total_cost_usd\": 0.25}'\n"), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	e, fl := setupProject(t, "agents:\n  fake: {harness: claude-code}\n", `
steps:
  attempts:
    parallel: {count: 3, agent: fake, prompt: x, select: judge, judge: fake}
`)
	r, steps := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	fl.Limits.MaxCostUSD = .9
	over, _ := runFlow(t, e, fl, nil)
	if over.Status != store.StatusLimit || over.CostUSD != 1 {
		t.Fatalf("last step overrun: %+v", over)
	}
	if r.CostUSD != 1.0 || steps[0].CostUSD != 1.0 {
		t.Fatalf("want cost 1.0 (3 branches + judge), got run=%v step=%v", r.CostUSD, steps[0].CostUSD)
	}
}
