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

// repoSource is a writable repo of a parallel step.
type repoSource struct {
	name   string
	src    workspace.Source
	common string // Git directory shared by all worktrees of its repository
	inMain bool   // in the same Git repository as the branch's workdir
}

// repoSources looks up the step's repos before any worktree exists, because a
// failed run keeps its worktrees.
func (e *Engine) repoSources(ctx context.Context, tctx *Context, names []string) ([]repoSource, error) {
	if _, _, err := e.repoDirs(tctx, names); err != nil {
		return nil, err
	}
	var out []repoSource
	for _, name := range names {
		if !e.Project.Repos[name].Write {
			continue
		}
		src, err := workspace.Resolve(ctx, repoPath(tctx.Repos, name))
		if err != nil {
			return nil, fmt.Errorf("repo %s: %w", name, err)
		}
		common, err := workspace.CommonDir(ctx, src.Repo)
		if err != nil {
			return nil, fmt.Errorf("repo %s: %w", name, err)
		}
		out = append(out, repoSource{name: name, src: src, common: common})
	}
	return out, nil
}

// markMain finds the repos in workdir's Git repository, which will use the
// branch's main worktree. A repo can be in another worktree of it, such as the
// original checkout when workdir is an earlier winner's. That only works if
// workdir has the repo's commits; the branch would silently miss them.
func markMain(ctx context.Context, workdir string, repos []repoSource) ([]repoSource, error) {
	if len(repos) == 0 {
		return nil, nil
	}
	main, err := workspace.Resolve(ctx, workdir)
	if err != nil {
		return nil, err
	}
	common, err := workspace.CommonDir(ctx, main.Repo)
	if err != nil {
		return nil, err
	}
	repos = slices.Clone(repos)
	for i, r := range repos {
		if r.common != common {
			continue
		}
		if r.src.Repo != main.Repo {
			ok, err := workspace.Contains(ctx, main.Repo, main.Commit, r.src.Commit)
			if err != nil {
				return nil, fmt.Errorf("repo %s: %w", r.name, err)
			}
			if !ok {
				return nil, fmt.Errorf("repo %s: %s is another worktree of the main workdir's repository, with commits that %s doesn't have", r.name, r.src.Repo, main.Repo)
			}
		}
		repos[i].inMain = true
	}
	return repos, nil
}

// isolateRepos gives a branch its own worktree of each writable repo. A repo
// inside a Git repository the branch already has a worktree of reuses that
// worktree. It returns the branch's repo paths and the worktrees it created,
// which may be set even when err is not nil.
func isolateRepos(ctx context.Context, batch *workspace.Batch, main *workspace.Checkout, repos []repoSource,
	c *Context, name string) (map[string]any, []repoCheckout, error) {
	out := maps.Clone(c.Repos)
	have := map[string]*workspace.Checkout{}
	var created []repoCheckout
	for _, r := range repos {
		w := have[r.src.Repo]
		if r.inMain {
			w = main
		}
		if w == nil {
			var err error
			if w, err = batch.Create(ctx, r.src.Repo, c.RunDir, c.RunID, name+"."+r.name); err != nil {
				return out, created, fmt.Errorf("repo %s: %w", r.name, err)
			}
			have[r.src.Repo] = w
			created = append(created, repoCheckout{r.name, w})
		}
		out[r.name] = filepath.Join(w.Root, r.src.Prefix)
	}
	return out, created, nil
}

// repoCheckout is a worktree of a declared repo created for one branch.
type repoCheckout struct {
	name     string
	checkout *workspace.Checkout
}
