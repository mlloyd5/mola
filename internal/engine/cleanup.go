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
		decision := "keep"
		switch {
		case c.Winner || c.Error != "" || !winners[c.Seq] || c.State != "clean":
		case !e.owned(r.ID, c):
			decision = "keep: ownership mismatch"
		default:
			if _, err := os.Lstat(c.Worktree); os.IsNotExist(err) {
				decision = "already removed"
			} else if err != nil {
				decision = "keep: " + err.Error()
			} else if err = e.checkRemoval(ctx, c, apply); err != nil {
				decision = "keep: " + err.Error()
			} else if apply {
				decision = "removed"
			} else {
				decision = "eligible"
			}
		}
		out = append(out, Disposition{c.Worktree, e.Store.Secrets.Redact(decision)})
	}
	return out, ctx.Err()
}

func (e *Engine) owned(run string, c store.Candidate) bool {
	name := filepath.Base(c.Worktree)
	return c.Branch == "mola/"+run+"/"+name && c.Worktree == filepath.Join(e.Project.Settings.StateDir, "runs", run, "worktrees", name) &&
		(c.Backend == workspace.Git || c.Backend == workspace.Worktrunk)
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
