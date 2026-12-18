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
	repos         map[string]string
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
	Repos      map[string]string `json:"repos,omitempty"`
	promptHash string
	checkout   *workspace.Checkout
	extra      []repoCheckout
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

	// Everything derived from shared run state is prepared here, before any
	// goroutine starts; branches only read their own copies.
	baseEnv := e.env(st.ID, rs)
	specs := pa.Resolved()
	results := make([]BranchResult, len(specs))
	infos := make([]*BranchInfo, len(specs))
	batch := workspace.Batch{Backend: e.Project.Settings.Workspace.Backend}
	var patch []byte
	if pa.Experiment != "" {
		var err error
		patch, err = e.prepareExperiment(ctx, st, rs, &batch)
		if err != nil {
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
		if err != nil {
			results[i].Error = err.Error()
			continue
		}
		info.Workdir = wd
		if pa.Worktree {
			name := fmt.Sprintf("%s-%d", st.ID, i)
			if visit > 1 {
				name = fmt.Sprintf("%s-v%d-%d", st.ID, visit, i)
			}
			checkout, err := batch.Create(ctx, wd, rs.ctx.RunDir, rs.ctx.RunID, name)
			if err != nil {
				results[i].Error = err.Error()
				continue
			}
			info.Workdir, info.Branch = checkout.Dir, checkout.Branch
			results[i].Worktree, results[i].Branch, results[i].checkout = checkout.Root, checkout.Branch, checkout
			if err := workspace.Apply(ctx, checkout.Root, patch); err != nil {
				results[i].Error = err.Error()
			} else if err := e.branchRepos(ctx, &batch, checkout, pa, rs.ctx, name, info, &results[i]); err != nil {
				results[i].Error = err.Error()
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
	var ok []BranchResult
	for _, r := range results {
		if r.Error == "" {
			ok = append(ok, r)
		} else {
			e.Log.Warn("parallel branch failed", "step", st.ID, "branch", r.Index, "agent", r.Agent, "error", r.Error)
		}
	}
	if len(ok) == 0 {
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
		winner = vote(ok)
	case config.SelectJudge:
		w, cost, err := e.judge(ctx, rs, st, rs.ctx, ok, baseEnv, timeout)
		res.cost += cost
		if err != nil {
			return fail(fmt.Errorf("judge: %w", err))
		}
		winner = w
	}

	for i, info := range infos {
		if p := info.pull; p != nil {
			p.won, p.score, p.minimize = i == winner, results[i].Score, pa.Minimize
		}
	}
	state.Branches, state.Winner = results, winner
	if winner >= 0 {
		w := results[winner]
		res.output = w.Output
		state.WinnerWorkdir, state.WinnerBranch = w.Workdir, w.Branch
		state.WinnerRepos = maps.Clone(rs.ctx.Repos)
		maps.Copy(state.WinnerRepos, w.Repos)
	}
	return res, nil
}

// branchRepos isolates the branch's writable repos and records their paths.
func (e *Engine) branchRepos(ctx context.Context, batch *workspace.Batch, main *workspace.Checkout, pa *config.Parallel,
	c *Context, name string, info *BranchInfo, r *BranchResult) error {
	paths, extra, err := e.isolateRepos(ctx, batch, main, pa, c.Repos, c.RunDir, c.RunID, name)
	r.extra = extra
	if err != nil {
		return err
	}
	info.repos = paths
	for _, repo := range pa.Repos {
		if paths[repo] != c.Repos[repo] {
			if r.Repos == nil {
				r.Repos = map[string]string{}
			}
			r.Repos[repo] = paths[repo]
		}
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
		r.Error = err.Error()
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
		src := workspace.Source{Commit: r.checkout.Base, EvaluationFiles: st.Parallel.EvaluationFiles}
		if err := src.CheckEvaluator(ctx, r.checkout.Root); err != nil {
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
// structurally); ties go to the group with the lowest branch index.
func vote(ok []BranchResult) int {
	counts := map[string]int{}
	first := map[string]int{}
	var order []string
	for _, r := range ok {
		k := voteKey(r.Output)
		if _, seen := first[k]; !seen {
			first[k] = r.Index
			order = append(order, k)
		}
		counts[k]++
	}
	best := order[0]
	for _, k := range order[1:] {
		if counts[k] > counts[best] {
			best = k
		}
	}
	return first[best]
}

func voteKey(out string) string {
	t := strings.TrimSpace(out)
	var v any
	if json.Unmarshal([]byte(t), &v) == nil {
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
