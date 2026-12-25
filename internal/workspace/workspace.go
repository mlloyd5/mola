// Package workspace manages isolated checkouts for a parallel competition.
package workspace

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/proc"
)

const (
	Git       = "git"
	Worktrunk = "worktrunk"
)

// Batch is used serially during setup. All branches from the same source
// checkout start at the same commit even if HEAD moves during provisioning.
type Batch struct {
	Backend string
	Pinned  *Source // optional baseline for named experiments
	Trust   *Trust  // of the run, if there is one
	bases   map[string]string
}

type Checkout struct {
	Backend, Repo, Root, Dir, Branch, Base string

	// Filters is what Recorded returned, for a Checkout that Create didn't make.
	Filters map[string]string

	trust  *Trust
	common string
}

// Recorded returns the filters that the repository's config had before an agent
// worked in w, by key. They can hold a password, so it has only their hashes.
func (w *Checkout) Recorded() map[string]string {
	sums := map[string]string{}
	for key, values := range w.trust.of(w.common) {
		for _, value := range values {
			sums[key] += hash([]byte(value)) + " "
		}
	}
	return sums
}

// find returns the checkout at w.Root, and a context with the filters that it had
// before an agent worked in it, or that it has now if no agent has limits.
// Without a record, as an older Mola left none, that has no filter of the
// repository's own config.
func (w *Checkout) find(ctx context.Context) (context.Context, *checkout, error) {
	c, err := mustFind(ctx, w.Root)
	if err != nil {
		return nil, nil, err
	}
	if w.trust != nil {
		return w.trust.Begin(ctx, false, w.Root), c, nil
	}
	now, err := c.filters(ctx)
	for key, values := range now.own {
		now.own[key] = slices.DeleteFunc(values, func(v string) bool { return !strings.Contains(w.Filters[key], hash([]byte(v))) })
	}
	return context.WithValue(ctx, trustedKey{}, trusted{c.common: now.own}), c, err
}

func mustFind(ctx context.Context, dir string) (*checkout, error) {
	c, err := findCheckout(ctx, dir)
	if err == nil && c == nil {
		err = fmt.Errorf("%s is not in a Git checkout", dir)
	}
	return c, err
}

// fill lets do write files to w, which Mola has just made: those of its commit,
// or of a patch. do gets the environment for its Git. If a file needs a filter
// that is off, or anything goes wrong, w is removed: nobody has worked in it.
func (w *Checkout) fill(ctx context.Context, patch []byte, do func(env []string) error) error {
	c, env, off, err := w.writing(ctx)
	if err == nil {
		err = c.canWrite(ctx, env, off, patch)
	}
	if err == nil {
		err = do(env)
	}
	if err == nil {
		if _, now, _, again := w.writing(ctx); again != nil || !slices.Equal(now, env) {
			err = errors.Join(errors.New("the Git config changed while Mola wrote the files"), again)
		}
	}
	if err == nil {
		return nil
	}
	return errors.Join(w.unfetched("the new worktree", err), w.remove(ctx, "--force"))
}

// writing is overrides for a Git that writes files to w. What is off in the
// checkout that w came from, or gone from there, is off here too.
func (w *Checkout) writing(ctx context.Context) (c *checkout, env []string, off map[string]bool, err error) {
	ctx, off = w.trust.Begin(ctx, false), map[string]bool{}
	for _, dir := range []string{w.Repo, w.Root} {
		if c, err = mustFind(ctx, dir); err != nil {
			return nil, nil, nil, err
		}
		var more map[string]bool
		if env, more, err = c.overrides(ctx, "smudge"); err != nil {
			return nil, nil, nil, err
		}
		maps.Copy(off, more)
	}
	return c, quiet(env), off, nil
}

func (b *Batch) Create(ctx context.Context, dir, runDir, runID, name string) (*Checkout, error) {
	if filepath.Base(name) != name || name == "." || name == ".." {
		return nil, fmt.Errorf("invalid workspace name %q", name)
	}
	repo, prefix, err := locate(ctx, dir)
	if err != nil {
		return nil, err
	}
	if b.Trust == nil {
		b.Trust = &Trust{}
	}
	source, err := mustFind(ctx, repo)
	if err != nil {
		return nil, err
	}
	base := b.bases[repo]
	if b.Pinned != nil {
		if repo != b.Pinned.Repo || prefix != b.Pinned.Prefix {
			return nil, fmt.Errorf("experiment requires a common source directory")
		}
		base = b.Pinned.Commit
	}
	if base == "" {
		if b.bases == nil {
			b.bases = make(map[string]string)
		}
		base, err = startCommit(ctx, repo)
		if err != nil {
			return nil, err
		}
		b.bases[repo] = base
	}
	w := &Checkout{Backend: b.Backend, Repo: repo, Root: filepath.Join(runDir, "worktrees", name),
		Branch: "mola/" + runID + "/" + name, Base: base, trust: b.Trust, common: source.common}
	w.Dir = filepath.Join(w.Root, prefix)
	if _, err := os.Lstat(w.Root); !os.IsNotExist(err) {
		return nil, fmt.Errorf("workspace path unavailable: %s", w.Root)
	}
	add, env := []string{"worktree", "add", "-b", w.Branch, w.Root, w.Base}, []string(nil)
	limited := b.Trust.limited() // hooks and new filters can then be an agent's
	if limited {
		if env, _, err = source.overrides(b.Trust.Begin(ctx, false), "smudge"); err != nil {
			return nil, err
		}
		// Which filters apply shows only in the worktree itself.
		add, env = slices.Insert(add, 2, "--no-checkout"), quiet(env)
	}
	switch {
	case b.Backend == Git, b.Backend == Worktrunk && limited: // wt can't leave out the files
		_, err = commandWith(ctx, repo, env, Git, add...)
	case b.Backend == Worktrunk:
		_, err = command(ctx, repo, "wt", "switch", "--create", w.Branch, "--base", w.Base, "--path", w.Root, "--no-cd", "--no-hooks")
	default:
		return nil, fmt.Errorf("unknown workspace backend %q", b.Backend)
	}
	if err != nil {
		return nil, err
	}
	// Never run an agent in a checkout the backend silently redirected.
	head, err := w.head(ctx)
	if err != nil {
		return nil, err
	}
	if head != w.Base {
		return nil, fmt.Errorf("workspace %s: expected base %s, got %s", w.Root, w.Base, head)
	}
	if limited {
		if err := w.fill(ctx, nil, func(env []string) error {
			_, err := commandWith(ctx, w.Root, env, Git, "reset", "--hard", "--no-recurse-submodules")
			return err
		}); err != nil {
			return nil, fmt.Errorf("new worktree of %s: %w", repo, err)
		}
	}
	c, err := mustFind(ctx, w.Root)
	if err != nil {
		return nil, err
	}
	b.Trust.learn(ctx, source, c) // a worktree can have config of its own
	return w, nil
}

// locate returns the Git top-level directory containing dir and dir's
// path relative to it ("" or ending in a slash).
func locate(ctx context.Context, dir string) (repo, prefix string, err error) {
	if repo, err = git(ctx, dir, "rev-parse", "--show-toplevel"); err != nil {
		return "", "", err
	}
	prefix, err = git(ctx, dir, "rev-parse", "--show-prefix")
	return repo, prefix, err
}

// CommonDir returns the Git directory shared by every worktree of the
// repository containing dir.
func CommonDir(ctx context.Context, dir string) (string, error) {
	common, err := git(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(common)
}

// startCommit is the commit that a new worktree starts from.
func startCommit(ctx context.Context, dir string) (string, error) {
	commit, err := git(ctx, dir, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", fmt.Errorf("find the commit at HEAD: %w", err)
	}
	return commit, nil
}

// Contains reports whether commit's history includes ancestor.
func Contains(ctx context.Context, repo, commit, ancestor string) (bool, error) {
	missing, err := git(ctx, repo, "rev-list", "--max-count=1", ancestor, "^"+commit)
	return missing == "", err
}

func (w *Checkout) head(ctx context.Context) (string, error) {
	top, err := git(ctx, w.Root, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	root, err := filepath.EvalSymlinks(w.Root)
	if err != nil || root != top {
		return "", fmt.Errorf("unexpected workspace root %q (wanted %q)", top, w.Root)
	}
	ref, err := git(ctx, w.Root, "symbolic-ref", "HEAD")
	if err != nil || ref != "refs/heads/"+w.Branch {
		return "", fmt.Errorf("workspace %s no longer on branch %s", w.Root, w.Branch)
	}
	return git(ctx, w.Root, "rev-parse", "HEAD")
}

// ProjectSummary writes a small, non-authoritative label for wt list. Use
// the recorded branch rather than whichever branch the worker left current.
func (w *Checkout) ProjectSummary(ctx context.Context, summary string) error {
	if w.Backend != Worktrunk {
		return fmt.Errorf("branch variables require Worktrunk")
	}
	_, err := command(ctx, w.Repo, "wt", "config", "state", "vars", "set", "mola="+summary, "--branch", w.Branch)
	return err
}

// Inspect includes ignored files: even a normal git worktree remove can discard them.
func (w *Checkout) Inspect(ctx context.Context) (head string, dirty bool, err error) {
	head, err = w.head(ctx)
	if err != nil {
		return "", false, err
	}
	ctx, c, err := w.find(ctx)
	if err != nil {
		return "", false, err
	}
	dirty, err = c.dirty(ctx, look{untracked: "normal", ignored: true})
	return head, dirty, err
}

// CheckRemovable fails if the checkout changed since recordedHead was
// recorded, or if Git would refuse to remove it. Git only says so when asked
// to remove it, which is too late for a branch with several worktrees.
func (w *Checkout) CheckRemovable(ctx context.Context, recordedHead string) error {
	head, dirty, err := w.Inspect(ctx)
	if err != nil {
		return err
	}
	if head != recordedHead {
		return fmt.Errorf("workspace changed")
	}
	if dirty {
		// Only a filter of the repository's own can be turned off.
		ctx, c, err := w.find(ctx)
		if err != nil {
			return err
		}
		if _, off, err := c.overrides(ctx, "clean"); err != nil || len(off) == 0 {
			return errors.Join(fmt.Errorf("workspace changed"), err)
		}
		return fmt.Errorf("workspace changed, or only seems to: Mola has no record that a filter in the repository's Git config was there before the run, so it didn't run it. If git status --ignored in %s lists nothing, remove it with git worktree remove", w.Root)
	}
	if locked, err := w.gitPathExists(ctx, "locked"); err != nil {
		return err
	} else if locked {
		return fmt.Errorf("worktree is locked")
	}
	sub, err := w.hasSubmodule(ctx)
	if err != nil {
		return err
	}
	if sub {
		return fmt.Errorf("worktree has an initialized submodule")
	}
	return nil
}

// hasSubmodule makes the same checks as git worktree remove: a modules
// directory from git submodule update, or a repository at a submodule's path.
func (w *Checkout) hasSubmodule(ctx context.Context) (bool, error) {
	if found, err := w.gitPathExists(ctx, "modules"); err != nil || found {
		return found, err
	}
	files, err := lsFiles(ctx, w.Root, nil, nil)
	return slices.ContainsFunc(files, func(e entry) bool {
		_, err := os.Lstat(filepath.Join(w.Root, e.name, ".git"))
		return e.mode == submoduleMode && err == nil
	}), err
}

func (w *Checkout) gitPathExists(ctx context.Context, name string) (bool, error) {
	path, err := git(ctx, w.Root, "rev-parse", "--path-format=absolute", "--git-path", name)
	if err != nil {
		return false, err
	}
	if _, err = os.Lstat(path); os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

// Remove only retires an unchanged, clean checkout. It never force-removes files
// or deletes the candidate branch. Worktrunk would do the same, and keep its
// notes about the branch, but first look with a merge whether the branch is
// merged. That runs merge drivers of the repository's config.
func (w *Checkout) Remove(ctx context.Context, recordedHead string) error {
	err := w.CheckRemovable(ctx, recordedHead)
	if err != nil {
		return err
	}
	return w.remove(ctx)
}

func (w *Checkout) remove(ctx context.Context, flags ...string) error {
	ctx, c, err := w.find(ctx)
	if err != nil {
		return err
	}
	env, _, err := c.overrides(ctx, "clean") // Git looks at the files first, as Inspect did
	if err != nil {
		return err
	}
	_, err = commandWith(ctx, w.Repo, quiet(env), Git, append(append([]string{"worktree", "remove"}, flags...), w.Root)...)
	return err
}

// gitConfig is the environment that adds settings to the owner's own ones of
// this kind, for each Git that a command starts.
func gitConfig(settings ...string) string {
	all := os.Getenv("GIT_CONFIG_PARAMETERS")
	for _, s := range settings {
		all += " '" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	return "GIT_CONFIG_PARAMETERS=" + strings.TrimSpace(all)
}

// command runs a program that the owner's setup may change. To only look at a
// repository, use git.
func command(ctx context.Context, dir, name string, args ...string) (string, error) {
	return commandWith(ctx, dir, nil, name, args...)
}

func commandWith(ctx context.Context, dir string, env []string, name string, args ...string) (string, error) {
	r, err := proc.Run(ctx, proc.Cmd{Name: name, Args: args, Dir: dir, Env: env, Timeout: 2 * time.Minute})
	if err != nil {
		return "", err
	}
	if r.ExitCode != 0 {
		return "", fmt.Errorf("%s %s: %s", name, strings.Join(args, " "), strings.TrimSpace(r.Stderr))
	}
	return strings.TrimRight(r.Stdout, "\r\n"), nil
}
