package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/proc"
)

// BranchInfo is available to branch templates as .Branch.
type BranchInfo struct {
	Index   int
	Agent   string
	Workdir string
	Branch  string // git branch name when worktree: true, else ""
}

// BranchResult records one branch of a parallel step. It is visible as
// .Steps.<id>.Branches and, for judge prompts, .Candidates.
type BranchResult struct {
	Index    int      `json:"index"`
	Agent    string   `json:"agent"`
	Output   string   `json:"output"`
	Score    *float64 `json:"score,omitempty"`
	Cost     float64  `json:"cost,omitempty"`
	Error    string   `json:"error,omitempty"`
	Workdir  string   `json:"workdir,omitempty"`  // where the agent ran
	Branch   string   `json:"branch,omitempty"`   // git branch (worktree: true)
	Worktree string   `json:"worktree,omitempty"` // worktree root (worktree: true)
	repo     string   // main checkout the worktree belongs to
}

const defaultJudgePrompt = `You are judging {{ len .Candidates }} candidate answers to the same task and must pick the best one.
{{ range .Candidates }}
=== Candidate {{ .Index }} (agent {{ .Agent }}) ===
{{ .Output }}
{{ end }}
Reply with only a JSON object: {"winner": <candidate index>, "reason": "<one sentence>"}
`

func (e *Engine) execParallel(ctx context.Context, st *config.Step, rs *runState, timeout time.Duration) (stepResult, error) {
	pa := st.Parallel
	mode := pa.SelectMode()
	state := rs.ctx.Steps[st.ID]
	visit := state.Visits
	state.Branches, state.Winner, state.WinnerWorkdir, state.WinnerBranch = nil, -1, "", ""

	// Everything derived from shared run state is prepared here, before any
	// goroutine starts; branches only read their own copies.
	baseEnv := e.env(st.ID, rs)
	specs := pa.Resolved()
	results := make([]BranchResult, len(specs))
	infos := make([]*BranchInfo, len(specs))
	for i, b := range specs {
		results[i] = BranchResult{Index: i, Agent: b.Agent}
		info := &BranchInfo{Index: i, Agent: b.Agent}
		infos[i] = info
		tctx := e.branchContext(rs.ctx, info)
		// Base workdir: branch/step template, else the agent's own workdir.
		wdTmpl := b.Workdir
		if wdTmpl == "" {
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
			repo, root, sub, gitBranch, err := addWorktree(ctx, wd, rs.ctx.RunDir, rs.ctx.RunID, name)
			if err != nil {
				results[i].Error = err.Error()
				continue
			}
			info.Workdir, info.Branch = sub, gitBranch
			results[i].Worktree, results[i].Branch, results[i].repo = root, gitBranch, repo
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
		e.cleanupWorktrees(results, -1, true)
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

	state.Branches, state.Winner = results, winner
	if winner >= 0 {
		w := results[winner]
		res.output = w.Output
		state.WinnerWorkdir, state.WinnerBranch = w.Workdir, w.Branch
	}
	e.cleanupWorktrees(results, winner, mode != config.SelectAll)
	return res, nil
}

// branchContext gives a branch its own shallow copy of the run context. The
// maps inside are shared but only read while branches run.
func (e *Engine) branchContext(c *Context, info *BranchInfo) *Context {
	cp := *c
	cp.Branch = info
	cp.Candidates = nil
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
	hr, agent, err := e.runPrompt(ctx, rs, false, st.ID, b.Agent, src, name, info.Workdir, tctx, env, timeout)
	r.Agent, r.Output, r.Cost = agent, hr.Text, hr.CostUSD
	info.Agent = agent
	outFile := filepath.Join(c.RunDir, fmt.Sprintf("%03d-%s-b%d.out", c.Iteration, st.ID, i))
	_ = os.WriteFile(outFile, []byte(hr.Text), 0o644)
	if err != nil {
		r.Error = err.Error()
		return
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
	if err == nil && pr.ExitCode != 0 {
		err = fmt.Errorf("exited %d: %s", pr.ExitCode, tail(pr.Stderr))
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
	src := pa.JudgePrompt
	if src == "" {
		src = defaultJudgePrompt
	}
	hr, _, err := e.runPrompt(ctx, rs, true, st.ID, pa.Judge, src, st.ID+".judge", "", tctx, env, timeout)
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
		return -1, hr.CostUSD, fmt.Errorf(`reply has no numeric "winner": %s`, truncateStr(hr.Text, 200))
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

// addWorktree creates a git worktree for the repo containing dir at
// <runDir>/worktrees/<name> on a new branch mola/<runID>/<name>. It returns
// the repo top level, the worktree root, the path in it corresponding to dir,
// and the branch.
func addWorktree(ctx context.Context, dir, runDir, runID, name string) (top, root, sub, branch string, err error) {
	top, err = git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", "", "", "", fmt.Errorf("worktree: %s is not in a git repo: %w", dir, err)
	}
	rel, err := filepath.Rel(evalSymlinks(top), evalSymlinks(dir))
	if err != nil || strings.HasPrefix(rel, "..") {
		rel = "."
	}
	root = filepath.Join(runDir, "worktrees", name)
	branch = "mola/" + runID + "/" + name
	if _, err := git(ctx, top, "worktree", "add", "-b", branch, root, "HEAD"); err != nil {
		return "", "", "", "", fmt.Errorf("worktree: %w", err)
	}
	return top, root, filepath.Join(root, rel), branch, nil
}

// cleanupWorktrees removes the worktrees of every branch except keep (their
// git branches stay). With removeLosers false nothing is removed.
func (e *Engine) cleanupWorktrees(results []BranchResult, keep int, removeLosers bool) {
	if !removeLosers {
		return
	}
	for _, r := range results {
		if r.Worktree == "" || r.Index == keep {
			continue
		}
		if _, err := git(context.Background(), r.repo, "worktree", "remove", "--force", r.Worktree); err != nil {
			e.Log.Warn("remove worktree", "path", r.Worktree, "error", err)
		}
	}
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	r, err := proc.Run(ctx, proc.Cmd{Name: "git", Args: append([]string{"-C", dir}, args...), Timeout: 2 * time.Minute})
	if err != nil {
		return "", err
	}
	if r.ExitCode != 0 {
		return "", errors.New("git " + strings.Join(args, " ") + ": " + tail(r.Stderr))
	}
	return strings.TrimSpace(r.Stdout), nil
}

func evalSymlinks(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func truncateStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
