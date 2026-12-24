package engine

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/workspace"
)

// repoPaths maps every repo in mola.yaml to its configured path.
func (e *Engine) repoPaths() map[string]any {
	out := make(map[string]any, len(e.Project.Repos))
	for name, r := range e.Project.Repos {
		out[name] = r.Path
	}
	return out
}

func repoPath(paths map[string]any, name string) string {
	path, _ := paths[name].(string)
	return path
}

func repoEnv(paths map[string]any) []string {
	var env []string
	for _, name := range slices.Sorted(maps.Keys(paths)) {
		env = append(env, config.RepoEnv(name)+"="+repoPath(paths, name))
	}
	return env
}

// repoDirs returns the directories of the step's and the agent's repos, as
// the template context sees them, checking that each exists. write holds
// those the agent may change.
func (e *Engine) repoDirs(tctx *Context, lists ...[]string) (dirs, write []string, err error) {
	var names []string
	for _, l := range lists {
		for _, n := range l {
			if !slices.Contains(names, n) {
				names = append(names, n)
			}
		}
	}
	for _, n := range names {
		dir := repoPath(tctx.Repos, n)
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return nil, nil, fmt.Errorf("repo %s: %s is not a directory", n, dir)
		}
		dirs = append(dirs, dir)
		if e.Project.Repos[n].Write {
			write = append(write, dir)
		}
	}
	return dirs, write, nil
}

// isolateRepos gives a branch its own worktree of each writable repo in
// parallel.repos. A repo inside a Git repository the branch already has a
// worktree of reuses that worktree. It returns the branch's repo paths and
// the worktrees it created, which may be set even when err is not nil.
func (e *Engine) isolateRepos(ctx context.Context, batch *workspace.Batch, main *workspace.Checkout, pa *config.Parallel,
	paths map[string]any, runDir, runID, name string) (map[string]any, []repoCheckout, error) {
	out := maps.Clone(paths)
	have := map[string]*workspace.Checkout{main.Repo: main}
	var created []repoCheckout
	for _, repo := range pa.Repos {
		if !e.Project.Repos[repo].Write {
			continue
		}
		top, prefix, err := workspace.Locate(ctx, repoPath(paths, repo))
		if err != nil {
			return out, created, fmt.Errorf("repo %s: %w", repo, err)
		}
		w := have[top]
		if w == nil {
			if w, err = batch.Create(ctx, repoPath(paths, repo), runDir, runID, name+"."+repo); err != nil {
				return out, created, fmt.Errorf("repo %s: %w", repo, err)
			}
			have[top] = w
			created = append(created, repoCheckout{repo, w})
		}
		out[repo] = filepath.Join(w.Root, prefix)
	}
	return out, created, nil
}

// repoCheckout is a worktree of a declared repo created for one branch.
type repoCheckout struct {
	name     string
	checkout *workspace.Checkout
}
