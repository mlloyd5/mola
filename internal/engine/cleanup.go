package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/workspace"
)

type Disposition struct {
	Path     string `json:"path"`
	Decision string `json:"decision"`
}

// Cleanup never normalizes a dirty tree to make it removable. A patch cannot
// prove that ignored files, index state and evaluator edits are recoverable.
func (e *Engine) Cleanup(ctx context.Context, id string, apply bool) ([]Disposition, error) {
	r, err := e.Store.LookupRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if r.Status != store.StatusSucceeded {
		return nil, fmt.Errorf("only successful runs are eligible for cleanup")
	}
	cs, err := e.Store.RunCandidates(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	winners := map[int]bool{}
	for _, c := range cs {
		if c.Winner {
			winners[c.Seq] = true
		}
	}
	out := []Disposition{}
	for _, c := range cs {
		if c.Worktree == "" {
			continue
		}
		var results []removal
		switch {
		case c.Winner || c.Error != "" || !winners[c.Seq] || !c.Clean():
			results = keepAll(c, "keep")
		case !e.ownedAll(r.ID, c):
			results = keepAll(c, "keep: ownership mismatch")
		default:
			results = e.removeCandidate(ctx, c, apply)
		}
		for _, x := range results {
			out = append(out, Disposition{x.path, e.Store.Secrets.Redact(x.decision)})
		}
	}
	return out, ctx.Err()
}

type removal struct {
	path, decision string
	err            error
}

func keepAll(c store.Candidate, decision string) []removal {
	out := []removal{{path: c.Worktree, decision: decision}}
	for _, r := range c.Repos {
		out = append(out, removal{path: r.Worktree, decision: decision})
	}
	return out
}

// removeCandidate checks the candidate's main worktree and each repo
// worktree, and with apply removes them only if every one passes, so a
// branch's repos are kept or retired together.
func (e *Engine) removeCandidate(ctx context.Context, c store.Candidate, apply bool) []removal {
	type target struct {
		path  string
		check func(apply bool) error
	}
	targets := []target{{c.Worktree, func(apply bool) error { return e.checkRemoval(ctx, c, apply) }}}
	for _, r := range c.Repos {
		w := workspace.Checkout{Backend: r.Backend, Repo: r.Repo, Root: r.Worktree, Branch: r.Branch, Base: r.Base}
		targets = append(targets, target{r.Worktree, func(apply bool) error {
			head, dirty, err := w.Inspect(ctx)
			if err != nil {
				return err
			}
			if dirty || head != r.Head {
				return fmt.Errorf("workspace changed")
			}
			if apply {
				return w.Remove(ctx, r.Head)
			}
			return nil
		}})
	}
	out := make([]removal, len(targets))
	present, failed := false, false
	for i, t := range targets {
		out[i].path = t.path
		if _, err := os.Lstat(t.path); os.IsNotExist(err) {
			out[i].decision = "already removed"
			continue
		} else if err != nil {
			out[i].err = err
		} else {
			present = true
			out[i].err = t.check(false)
		}
		if out[i].err != nil {
			out[i].decision, failed = "keep: "+out[i].err.Error(), true
		} else {
			out[i].decision = "eligible"
		}
	}
	if !present {
		return out
	}
	for i, t := range targets {
		switch {
		case out[i].decision == "already removed" || out[i].err != nil:
		case failed:
			out[i].decision = "keep: another worktree of this branch was kept"
		case apply:
			if out[i].err = t.check(true); out[i].err != nil {
				out[i].decision = "keep: " + out[i].err.Error()
			} else {
				out[i].decision = "removed"
			}
		}
	}
	return out
}

func (e *Engine) owned(run string, c store.Candidate) bool {
	name := filepath.Base(c.Worktree)
	return c.Branch == "mola/"+run+"/"+name && c.Worktree == filepath.Join(e.Project.Settings.StateDir, "runs", run, "worktrees", name) &&
		(c.Backend == workspace.Git || c.Backend == workspace.Worktrunk)
}

// ownedAll applies owned to the candidate's repo worktrees too.
func (e *Engine) ownedAll(run string, c store.Candidate) bool {
	if !e.owned(run, c) {
		return false
	}
	for _, r := range c.Repos {
		if !e.owned(run, store.Candidate{Worktree: r.Worktree, Branch: r.Branch, Backend: r.Backend}) {
			return false
		}
	}
	return true
}

func (e *Engine) checkRemoval(ctx context.Context, c store.Candidate, apply bool) error {
	w := workspace.Checkout{Backend: c.Backend, Repo: c.Repo, Root: c.Worktree, Branch: c.Branch, Base: c.Base}
	head, dirty, err := w.Inspect(ctx)
	if err != nil {
		return err
	}
	if dirty || head != c.Head {
		return fmt.Errorf("workspace changed")
	}
	if c.Patch != "" {
		patch, err := workspace.ReadPatch(c.Patch, c.PatchSHA256)
		if err != nil {
			return err
		}
		src := workspace.Source{Repo: c.Repo, Commit: c.Base, Secrets: e.Store.Secrets}
		if err = src.Verify(ctx, patch, "true", time.Minute); err != nil {
			return err
		}
	}
	if apply {
		return w.Remove(ctx, c.Head)
	}
	return nil
}
