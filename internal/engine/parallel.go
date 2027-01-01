package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/proc"
	"github.com/mlloyd5/mola/internal/workspace"
)

// BranchInfo is available to branch templates as .Branch.
type BranchInfo struct {
	pull          *pull
	Experiment    string
	Parent        string
	BaselineScore *float64
	promptHash    string
	Index         int
	Agent         string
	Workdir       string
	Branch        string // git branch name when worktree: true, else ""
	repos         map[string]any
	worktrees     []string // that can be left behind after a forbidden change
}

// BranchResult records one branch of a parallel step. It is visible as
// .Steps.<id>.Branches and, for judge prompts, .Candidates.
type BranchResult struct {
	Index       int      `json:"index"`
	Agent       string   `json:"agent"`
	Output      string   `json:"output"`
	Score       *float64 `json:"score,omitempty"`
	Cost        float64  `json:"cost,omitempty"`
	Error       string   `json:"error,omitempty"`
	Workdir     string   `json:"workdir,omitempty"`  // where the agent ran
	Branch      string   `json:"branch,omitempty"`   // git branch (worktree: true)
	Worktree    string   `json:"worktree,omitempty"` // worktree root (worktree: true)
	Patch       string   `json:"patch,omitempty"`
	PatchSHA256 string   `json:"patch_sha256,omitempty"`
	// Repos are the branch's own worktree paths of writable repos.
	Repos      map[string]any `json:"repos,omitempty"`
	promptHash string
	checkout   *workspace.Checkout
	extra      []repoCheckout
	unchecked  bool     // an after hook broke
	inside     []string // the files of a forbidden change, see violation
}

const defaultJudgePrompt = `You are judging {{ len .Candidates }} candidate answers to the same task and must pick the best one.
{{ range .Candidates }}
=== Candidate {{ .Index }} {{ if .Agent }}(agent {{ .Agent }}){{ end }} ===
{{ .Output }}
{{ end }}
Reply with only a JSON object: {"winner": <candidate index>, "reason": "<one sentence>"}
`

func (e *Engine) execParallel(ctx context.Context, st *config.Step, rs *runState, timeout time.Duration) (stepResult, error) {
	pa := st.Parallel
	mode := pa.SelectMode()
	state := rs.ctx.Steps[st.ID]
	visit := state.Visits
	state.Branches, state.Winner, state.WinnerWorkdir, state.WinnerBranch, state.WinnerRepos = nil, -1, "", "", nil
	state.experiment = nil
	state.Judgment = ""
	state.Agreement, state.Votes = 0, nil

	// Everything derived from shared run state is prepared here, before any
	// goroutine starts; branches only read their own copies.
	baseEnv := e.env(st.ID, rs)
	specs := pa.Resolved()
	results := make([]BranchResult, len(specs))
	infos := make([]*BranchInfo, len(specs))
	batch := workspace.Batch{Backend: e.Project.Settings.Workspace.Backend, Trust: &rs.trust}
	var patch []byte
	if pa.Experiment != "" {
		var err error
		patch, err = e.prepareExperiment(ctx, st, rs, &batch)
		if err != nil {
			return stepResult{}, fmt.Errorf("step %s: %w", st.ID, err)
		}
	}
	var sources []repoSource
	if pa.Worktree {
		var err error
		if sources, err = e.repoSources(ctx, rs.ctx, pa.Repos); err != nil {
			return stepResult{}, fmt.Errorf("step %s: %w", st.ID, err)
		}
	}
	for i, b := range specs {
		results[i] = BranchResult{Index: i, Agent: b.Agent}
		info := &BranchInfo{Index: i, Agent: b.Agent}
		if x := state.experiment; x != nil {
			info.Experiment, info.Parent, info.BaselineScore = x.Name, x.Accepted, x.Score
		}
		infos[i] = info
		tctx := e.branchContext(rs.ctx, info)
		// Base workdir: branch/step template, else the agent's own workdir.
		wdTmpl := b.Workdir
		if wdTmpl == "" && pa.Experiment == "" {
			wdTmpl = e.Project.Agents[b.Agent].Workdir
		}
		wd, err := e.resolveWorkdir(st.ID, wdTmpl, tctx)
		if errors.Is(err, errNoWorkdir) { // before any branch has a worktree
			return stepResult{}, fmt.Errorf("step %s: %w", st.ID, err)
		}
		if err != nil {
			results[i].Error = err.Error()
		}
		info.Workdir = wd
	}
	project := ""
	if pa.Worktree {
		project, _ = workspace.Root(ctx, e.Project.Dir) // without it, nothing is left behind
	}
	for i, info := range infos {
		if results[i].Error != "" {
			continue
		}
		wd := info.Workdir
		if pa.Worktree {
			repos, err := markMain(ctx, wd, sources)
			if err != nil {
				results[i].Error = err.Error()
				continue
			}
			name := fmt.Sprintf("%s-%d", st.ID, i)
			if visit > 1 {
				name = fmt.Sprintf("%s-v%d-%d", st.ID, visit, i)
			}
			checkout, err := batch.Create(ctx, wd, rs.ctx.RunDir, rs.ctx.RunID, name)
			if err != nil {
				results[i].Error = err.Error()
				continue
			}
			if err := checkout.Apply(ctx, patch); err != nil {
				results[i].Error = err.Error()
				continue
			}
			info.Workdir, info.Branch = checkout.Dir, checkout.Branch
			results[i].Worktree, results[i].Branch, results[i].checkout = checkout.Root, checkout.Branch, checkout
			if err := branchRepos(ctx, &batch, checkout, repos, rs.ctx, name, info, &results[i]); err != nil {
				results[i].Error = err.Error()
			}
			// The next worktrees start from the same checkouts. Of those, only the
			// project's own is compared, so a commit in another one would go unseen.
			if checkout.Repo == project && len(results[i].extra) == 0 {
				info.worktrees = []string{checkout.Root}
			}
		}
		results[i].Workdir = info.Workdir
	}

	conc := pa.Concurrency
	if conc <= 0 || conc > len(specs) {
		conc = len(specs)
	}
	sem := make(chan struct{}, conc)
	var wg sync.WaitGroup
	for i, b := range specs {
		if results[i].Error != "" {
			continue
		}
		wg.Add(1)
		go func(i int, b config.Branch) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[i].Error = ctx.Err().Error()
				return
			}
			e.runBranch(ctx, rs, st, i, b, infos[i], rs.ctx, baseEnv, timeout, &results[i])
		}(i, b)
	}
	wg.Wait()
	delete(rs.again, st.ID) // a judge has another task

	res := stepResult{next: st.Next}
	for _, r := range results {
		res.cost += r.Cost
	}
	fail := func(err error) (stepResult, error) {
		state.Branches = results
		return res, fmt.Errorf("step %s: %w", st.ID, err)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	// If a hook stops the step before a choice, no branch has lost.
	noChoice := func() {
		for i, info := range infos {
			if info.pull != nil && results[i].Error == "" {
				info.pull.void = true
			}
		}
	}
	if why := rs.changed.Load(); why != nil {
		noChoice()
		return fail(errors.New(*why))
	}
	var ok []BranchResult
	for _, r := range results {
		// A broken check says nothing about the branch. Choosing among the
		// others would hide that, and the next run would do the same.
		if r.unchecked {
			noChoice()
			return fail(fmt.Errorf("branch %d: %s", r.Index, r.Error))
		}
		if r.Error == "" {
			ok = append(ok, r)
		} else {
			e.Log.Warn("parallel branch failed", "step", st.ID, "branch", r.Index, "agent", r.Agent, "error", r.Error)
		}
	}
	if len(ok) == 0 {
		if why := e.redo(ctx, st, rs, results); why != "" {
			state.Branches, res.next, res.refused = results, st.ID, why
			return res, nil
		}
		return fail(fmt.Errorf("all %d parallel branches failed: %s", len(results), results[0].Error))
	}

	winner := -1
	switch mode {
	case config.SelectAll:
		b, _ := json.Marshal(results)
		res.output = string(b)
	case config.SelectBest:
		winner = ok[0].Index
		for _, r := range ok[1:] {
			if (pa.Minimize && *r.Score < *results[winner].Score) || (!pa.Minimize && *r.Score > *results[winner].Score) {
				winner = r.Index
			}
		}
		res.score = results[winner].Score
		if !pa.MeetsThreshold(*res.score) {
			return fail(fmt.Errorf("best score %g misses threshold %g", *res.score, *pa.Threshold))
		}
	case config.SelectVote:
		var short string
		if len(pa.VoteFields) > 0 {
			var verdict map[string]any
			winner, verdict, state.Votes, short = voteFields(ok, pa.VoteFields, pa.Quorum)
			state.Agreement = 1
			for _, v := range state.Votes {
				state.Agreement = min(state.Agreement, v.Agreement)
			}
			b, _ := json.Marshal(verdict)
			res.output = string(b)
		} else {
			var count int
			winner, count = vote(ok, st.Output == "json")
			state.Agreement = float64(count) / float64(len(ok))
			if count < pa.Quorum {
				short = fmt.Sprintf("%d of %d branches agree", count, len(ok))
			}
		}
		if short != "" {
			// No branch won: none is rewarded or kept over the others.
			winner = -1
			if len(pa.VoteFields) == 0 {
				// Every reply, as in select: all, so it's JSON even if they aren't.
				b, _ := json.Marshal(results)
				res.output = string(b)
			}
			if st.Else == "" {
				if pa.Quorum > 0 {
					short = fmt.Sprintf("quorum %d not met: %s", pa.Quorum, short)
				}
				return fail(errors.New(short))
			}
			res.next = st.Else
		}
	case config.SelectJudge:
		w, cost, err := e.judge(ctx, rs, st, rs.ctx, ok, baseEnv, timeout)
		res.cost += cost
		if err != nil {
			if undecided(err) {
				noChoice()
			}
			return fail(fmt.Errorf("judge: %w", err))
		}
		winner = w
	}

	for i, info := range infos {
		if p := info.pull; p != nil {
			p.won, p.score, p.minimize = i == winner, results[i].Score, pa.Minimize
		}
	}
	// With one branch there is nothing to choose. The pool of its agent gets no
	// reward for that, so this comes after it.
	alone := mode == config.SelectAll && len(results) == 1
	if alone {
		winner = 0
	}
	state.Branches, state.Winner = results, winner
	if winner >= 0 {
		w := results[winner]
		if len(pa.VoteFields) == 0 && !alone {
			res.output = w.Output
		}
		state.WinnerWorkdir, state.WinnerBranch = w.Workdir, w.Branch
		state.WinnerRepos = maps.Clone(rs.ctx.Repos)
		maps.Copy(state.WinnerRepos, w.Repos)
	}
	return res, nil
}

// branchRepos isolates the branch's writable repos and records their paths.
func branchRepos(ctx context.Context, batch *workspace.Batch, main *workspace.Checkout, repos []repoSource,
	c *Context, name string, info *BranchInfo, r *BranchResult) error {
	paths, extra, err := isolateRepos(ctx, batch, main, repos, c, name)
	r.extra = extra
	if err != nil {
		return err
	}
	info.repos = paths
	for _, repo := range repos {
		if r.Repos == nil {
			r.Repos = map[string]any{}
		}
		r.Repos[repo.name] = paths[repo.name]
	}
	return nil
}

// branchContext gives a branch its own shallow copy of the run context. The
// maps inside are shared but only read while branches run.
func (e *Engine) branchContext(c *Context, info *BranchInfo) *Context {
	cp := *c
	cp.Branch = info
	cp.Candidates = nil
	if info != nil && info.repos != nil {
		cp.Repos = info.repos
	}
	return &cp
}

// runBranch runs one branch (and its score for select: best), filling r.
func (e *Engine) runBranch(ctx context.Context, rs *runState, st *config.Step, i int, b config.Branch, info *BranchInfo,
	c *Context, baseEnv []string, timeout time.Duration, r *BranchResult) {
	tctx := e.branchContext(c, info)
	src, name, err := e.promptSource(st.ID, b.Prompt, b.PromptFile)
	if err != nil {
		r.Error = err.Error()
		return
	}
	env := append(baseEnv[:len(baseEnv):len(baseEnv)],
		"MOLA_BRANCH_INDEX="+strconv.Itoa(i),
		"MOLA_BRANCH_WORKDIR="+info.Workdir,
		"MOLA_BRANCH="+info.Branch)
	env = append(env, repoEnv(info.repos)...)
	if info.Experiment != "" {
		baseScore := ""
		if info.BaselineScore != nil {
			baseScore = strconv.FormatFloat(*info.BaselineScore, 'g', -1, 64)
		}
		env = append(env, "MOLA_EXPERIMENT="+info.Experiment, "MOLA_PARENT_ATTEMPT="+info.Parent, "MOLA_BASELINE_SCORE="+baseScore)
	}
	hr, agent, err := e.runPrompt(ctx, rs, false, st.ID, b.Agent, src, name, info.Workdir, st.Parallel.Repos, tctx, env, timeout)
	r.Output, r.Cost = hr.Text, hr.CostUSD
	r.promptHash = info.promptHash
	if agent != "" {
		r.Agent, info.Agent = agent, agent
	}
	outFile := filepath.Join(c.RunDir, fmt.Sprintf("%03d-%s-b%d.out", c.Iteration, st.ID, i))
	if writeErr := writeArtifact(outFile, e.Store.Secrets.RedactJSON(hr.Text)); writeErr != nil {
		r.Error = fmt.Sprintf("branch output: %v", writeErr)
		return
	}
	if err != nil {
		r.Error, r.unchecked = err.Error(), brokenAfter(err)
		// Joined with another error it isn't one: then more went wrong.
		if v, ok := err.(*violation); ok {
			r.inside = v.inside
		}
		return
	}
	if st.Parallel.Checkpoint == "tracked" {
		path := strings.TrimSuffix(outFile, ".out") + ".patch"
		digest, err := r.checkout.Checkpoint(ctx, path, e.Store.Secrets)
		if err != nil {
			r.Error = "checkpoint: " + err.Error()
			return
		}
		r.Patch, r.PatchSHA256 = path, digest
		if err := r.checkout.CheckEvaluator(ctx, st.Parallel.EvaluationFiles); err != nil {
			r.Error = err.Error()
			return
		}
	}
	if st.Parallel.SelectMode() != config.SelectBest {
		return
	}
	cmd, err := render(st.ID+".score", st.Parallel.Score, tctx)
	if err != nil {
		r.Error = "score: " + err.Error()
		return
	}
	if timeout == 0 {
		timeout = defaultStepTimeout
	}
	pr, err := proc.Run(ctx, proc.Cmd{Name: "sh", Args: []string{"-c", cmd}, Dir: info.Workdir,
		Env: append(env, "MOLA_BRANCH_OUTPUT_FILE="+outFile), Timeout: timeout})
	if errors.Is(err, proc.ErrTimeout) {
		rs.timedOut.Store(true)
	}
	if err == nil && pr.ExitCode != 0 {
		err = fmt.Errorf("exited %d: %s", pr.ExitCode, e.tail(pr.Stderr))
	}
	if err == nil {
		var s float64
		if s, err = parseScore(pr.Stdout); err == nil {
			r.Score = &s
			return
		}
	}
	r.Error = "score: " + err.Error()
}

// judge asks the judge agent to pick one of the successful candidates.
func (e *Engine) judge(ctx context.Context, rs *runState, st *config.Step, c *Context, ok []BranchResult, env []string, timeout time.Duration) (int, float64, error) {
	pa := st.Parallel
	tctx := e.branchContext(c, nil)
	tctx.Candidates = ok
	if pa.Blind {
		tctx.Candidates = make([]BranchResult, len(ok))
		for i, b := range ok {
			tctx.Candidates[i] = BranchResult{Index: b.Index, Output: b.Output}
		}
	}
	src := pa.JudgePrompt
	if src == "" {
		src = defaultJudgePrompt
	}
	hr, _, err := e.runPrompt(ctx, rs, true, st.ID, pa.Judge, src, st.ID+".judge", "", nil, tctx, env, timeout)
	c.Steps[st.ID].Judgment = hr.Text
	if err != nil {
		return -1, hr.CostUSD, err
	}
	v, err := extractJSON(hr.Text)
	if err != nil {
		return -1, hr.CostUSD, fmt.Errorf("reply is not JSON: %w", err)
	}
	obj, _ := v.(map[string]any)
	n, isNum := obj["winner"].(float64)
	if !isNum {
		return -1, hr.CostUSD, fmt.Errorf(`reply has no numeric "winner": %s`, truncateStr(e.Store.Secrets.Redact(hr.Text), 200))
	}
	for _, r := range ok {
		if float64(r.Index) == n {
			return r.Index, hr.CostUSD, nil
		}
	}
	return -1, hr.CostUSD, fmt.Errorf("winner %v is not a successful candidate", n)
}

// vote returns the index of the most common output (JSON outputs compare
// structurally) and how many branches gave it; ties go to the group with the
// lowest branch index. With wrapped, JSON inside a fence or prose counts as
// that JSON.
func vote(ok []BranchResult, wrapped bool) (int, int) {
	keys := make([]string, len(ok))
	for i, r := range ok {
		keys[i] = voteKey(r.Output, wrapped)
	}
	i, n := plurality(keys)
	return ok[i].Index, n
}

// plurality returns the position of the first occurrence of the most common
// non-empty key and its count; ties go to the key seen first. With no
// non-empty key it returns -1, 0.
func plurality(keys []string) (int, int) {
	counts := map[string]int{}
	for _, k := range keys {
		if k != "" {
			counts[k]++
		}
	}
	best := -1
	for i, k := range keys {
		if k != "" && (best < 0 || counts[k] > counts[keys[best]]) {
			best = i
		}
	}
	if best < 0 {
		return -1, 0
	}
	return best, counts[keys[best]]
}

// Vote is the result of voting on one field: the winning value, how many of
// Total successful branches gave it, and that share as Agreement. A branch
// whose output lacks the field, gives null or isn't a JSON object counts in
// Total but votes for nothing; Cast leaves those out.
type Vote struct {
	Value     any     `json:"value"`
	Count     int     `json:"count"`
	Total     int     `json:"total"`
	Cast      int     `json:"cast"`
	Agreement float64 `json:"agreement"`
}

// voteFields votes on each field independently. Strings compare trimmed and
// case-insensitively; the verdict is the most common trimmed spelling among
// the branches that agree. The winner is the lowest-index branch that matches every
// field's verdict, or -1. short describes the first field
// that is under quorum or has no votes at all.
func voteFields(ok []BranchResult, fields []string, quorum int) (winner int, verdict map[string]any, votes map[string]Vote, short string) {
	objs := make([]map[string]any, len(ok))
	for i, r := range ok {
		v, _ := extractJSON(r.Output)
		objs[i], _ = v.(map[string]any)
	}
	verdict, votes = map[string]any{}, map[string]Vote{}
	keys := make([][]string, len(fields))
	winKeys := make([]string, len(fields))
	for f, name := range fields {
		keys[f] = make([]string, len(ok))
		cast := 0
		for i, o := range objs {
			if v, has := o[name]; has && v != nil {
				keys[f][i] = fieldKey(v)
				cast++
			}
		}
		i, n := plurality(keys[f])
		vt := Vote{Count: n, Total: len(ok), Cast: cast, Agreement: float64(n) / float64(len(ok))}
		if i >= 0 {
			winKeys[f] = keys[f][i]
			vt.Value = spelling(objs, name, keys[f], winKeys[f])
			verdict[name] = vt.Value
		}
		votes[name] = vt
		if short == "" && n == 0 {
			short = "no branch gave a value for " + name
		} else if short == "" && n < quorum {
			short = fmt.Sprintf("%s has %d of %d branches agreeing", name, n, len(ok))
		}
	}
	winner = -1
	for i := range ok {
		match := true
		for f := range fields {
			if winKeys[f] == "" || keys[f][i] != winKeys[f] {
				match = false
				break
			}
		}
		if match {
			winner = ok[i].Index
			break
		}
	}
	return winner, verdict, votes, short
}

// spelling returns the most common way, spaces trimmed, that the branches whose
// key is win wrote the field; ties go to the first. Case is kept because it can
// matter, as in a file name.
func spelling(objs []map[string]any, name string, keys []string, win string) any {
	written := make([]string, len(objs))
	for i, o := range objs {
		if keys[i] == win {
			b, _ := json.Marshal(trimmed(o[name]))
			written[i] = string(b)
		}
	}
	i, _ := plurality(written)
	return trimmed(objs[i][name])
}

func trimmed(v any) any {
	if s, isStr := v.(string); isStr {
		return strings.TrimSpace(s)
	}
	return v
}

func fieldKey(v any) string {
	v = trimmed(v)
	if s, isStr := v.(string); isStr {
		v = strings.ToLower(s)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func voteKey(out string, wrapped bool) string {
	t := strings.TrimSpace(out)
	var v any
	err := json.Unmarshal([]byte(t), &v)
	if err != nil && wrapped {
		v, err = extractJSON(t)
	}
	if err == nil {
		if b, err := json.Marshal(v); err == nil {
			return "json:" + string(b)
		}
	}
	return "text:" + t
}

func truncateStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
