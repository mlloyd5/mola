package engine

import (
	"context"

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
			Error: branch.Error, Score: branch.Score, CostUSD: branch.Cost, Workdir: branch.Workdir,
		}
		if w := branch.checkout; w != nil {
			c.Backend, c.Repo, c.Worktree, c.Branch, c.Base = w.Backend, w.Repo, w.Root, w.Branch, w.Base
			head, dirty, err := w.Inspect(ctx)
			c.Head = head
			switch {
			case err != nil:
				c.State = "unverified"
				e.Log.Warn("inspect worktree", "path", w.Root, "err", err)
			case dirty:
				c.State = "dirty"
			default:
				c.State = "clean"
			}
		}
		records = append(records, c)
	}
	return records
}

func (e *Engine) retireLosers(ctx context.Context, state *StepState, candidates []store.Candidate) {
	if state.Winner < 0 {
		return
	}
	for _, c := range candidates {
		if c.Winner || c.State == "" {
			continue
		}
		if c.State != "clean" {
			e.Log.Warn("keeping worktree", "path", c.Worktree, "state", c.State)
			continue
		}
		if err := state.Branches[c.Index].checkout.Remove(ctx, c.Head); err != nil {
			e.Log.Warn("remove worktree", "path", c.Worktree, "err", err)
		}
	}
}
