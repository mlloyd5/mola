package engine

import (
	"context"
	"fmt"

	"github.com/mlloyd5/mola/internal/workspace"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
)

// Snapshot every branch, including those which failed before selection. The
// head is an observation, not a complete checkpoint when there are local edits.
func (e *Engine) candidates(ctx context.Context, step *config.Step, state *StepState) []store.Candidate {
	var records []store.Candidate
	for _, branch := range state.Branches {
		a := e.Project.Agents[branch.Agent]
		c := store.Candidate{
			Index: branch.Index, Selection: step.Parallel.SelectMode(), Winner: branch.Index == state.Winner,
			Agent: branch.Agent, Harness: a.Harness, Model: a.Model, Output: branch.Output,
			Patch: branch.Patch, PatchSHA256: branch.PatchSHA256,
			Error: branch.Error, Score: branch.Score, CostUSD: branch.Cost, Workdir: branch.Workdir,
		}
		if x := state.experiment; x != nil {
			c.Experiment, c.Parent, c.Generation = x.Name, x.Accepted, x.Generation
			c.PromptSHA256 = branch.promptHash
			c.AgentSHA256 = e.agentHash(a)
		}
		if w := branch.checkout; w != nil {
			c.Backend, c.Repo, c.Worktree, c.Branch, c.Base = w.Backend, w.Repo, w.Root, w.Branch, w.Base
			c.Head, c.State = e.inspect(ctx, w)
			c.Filters = w.Recorded()
		}
		for _, x := range branch.extra {
			w := x.checkout
			r := store.RepoCheckout{Name: x.name, Backend: w.Backend, Repo: w.Repo, Worktree: w.Root, Branch: w.Branch, Base: w.Base}
			r.Head, r.State = e.inspect(ctx, w)
			r.Filters = w.Recorded()
			c.Repos = append(c.Repos, r)
		}
		records = append(records, c)
	}
	return records
}

func (e *Engine) inspect(ctx context.Context, w *workspace.Checkout) (head, state string) {
	head, dirty, err := w.Inspect(ctx)
	switch {
	case err != nil:
		e.Log.Warn("inspect worktree", "path", w.Root, "err", err)
		return head, "unverified"
	case dirty:
		return head, "dirty"
	}
	return head, "clean"
}

// warnKept names each worktree that stops its branch from being retired.
func (e *Engine) warnKept(c store.Candidate) {
	if c.State != "clean" {
		e.Log.Warn("keeping worktree", "path", c.Worktree, "state", c.State)
	}
	for _, r := range c.Repos {
		if r.State != "clean" {
			e.Log.Warn("keeping worktree", "path", r.Worktree, "state", r.State)
		}
	}
}

func (e *Engine) retireLosers(ctx context.Context, state *StepState, candidates []store.Candidate) {
	if e.Project.Settings.Workspace.ProjectVars {
		for _, c := range candidates {
			w := state.Branches[c.Index].checkout
			if w == nil {
				continue
			}
			summary := fmt.Sprintf("%s:%d:%d", c.RunID, c.Seq, c.Index)
			if c.Experiment != "" {
				summary += " " + c.Experiment
			}
			if c.Error != "" {
				summary += " failed"
			} else if c.Winner {
				summary += " winner"
			}
			if c.Score != nil {
				summary += fmt.Sprintf(" %g", *c.Score)
			}
			if err := w.ProjectSummary(ctx, summary); err != nil {
				e.Log.Warn("worktrunk variable", "branch", w.Branch, "err", err)
			}
		}
	}
	if state.Winner < 0 || e.Project.Settings.Workspace.Retention == "all" {
		return
	}
	for _, c := range candidates {
		if c.Winner || c.Error != "" || c.State == "" {
			continue
		}
		if !c.Clean() {
			e.warnKept(c)
			continue
		}
		if !e.ownedAll(c.RunID, c) {
			continue
		}
		for _, x := range e.removeCandidate(ctx, c, true) {
			if x.err != nil {
				e.Log.Warn("remove worktree", "path", x.path, "err", x.err)
			}
		}
	}
}
