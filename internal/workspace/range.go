package workspace

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

// MergeBase returns the commit from which commit went its own way from base,
// which is a commit or a branch in the repository that holds dir.
func MergeBase(ctx context.Context, dir, base, commit string) (string, error) {
	start, message := "", "no name of a commit"
	if !strings.HasPrefix(base, "-") {
		var err error
		if start, message, err = tryGit(ctx, dir, "rev-parse", "-q", "--verify", base+"^{commit}"); err != nil {
			return "", err
		}
	}
	if message != "" {
		return "", fmt.Errorf("the repository in %s has no commit or branch %q", dir, base)
	}
	common, message, err := tryGit(ctx, dir, "merge-base", strings.TrimSpace(start), commit)
	if err == nil && message != "" {
		err = fmt.Errorf("%s and commit %.12s have no history in common", base, commit)
	}
	return strings.TrimSpace(common), err
}

// Tips lists what every ref and every worktree of the repository that holds dir
// is at now.
func Tips(ctx context.Context, dir string) ([]string, error) {
	refs, err := git(ctx, dir, "for-each-ref", "--format=%(objectname)")
	if err != nil {
		return nil, err
	}
	trees, err := git(ctx, dir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	tips := strings.Fields(refs)
	for line := range strings.Lines(trees) {
		// One without a commit yet has only zeros.
		if at, ok := strings.CutPrefix(strings.TrimSpace(line), "HEAD "); ok && strings.Trim(at, "0") != "" {
			tips = append(tips, at)
		}
	}
	return unique(tips), nil
}

// InHistory reports whether commit is one of the tips or in the history of one. A
// tip that the repository doesn't have, as a broken ref, has no history.
func InHistory(ctx context.Context, dir, commit string, tips []string) (bool, error) {
	args := []string{"rev-list", "--max-count=1", "--ignore-missing", "--stdin"}
	out, message, err := runGit(ctx, dir, commit+"\n^"+strings.Join(tips, "\n^")+"\n", args...)
	out, err = finished(dir, args, out, message, err)
	return out == "", err
}

// betweenCommits are the flags for a diff of two commits that says the same
// whatever Git's config, attributes and submodule settings ask for.
var betweenCommits = []string{"--text", "--no-ext-diff", "--no-textconv", "--no-color", "--no-relative", "--ignore-submodules=none"}

// DiffBetween returns what changed from one commit to another, as text.
func DiffBetween(ctx context.Context, dir, from, to string) (string, error) {
	args := append([]string{"diff", "--src-prefix=a/", "--dst-prefix=b/", "-U3"}, betweenCommits...)
	return git(ctx, dir, append(args, from, to, "--")...)
}

// Committed lists the control files and the protected ones that differ between
// two commits of the checkout that holds r.Workdir.
func (r Rules) Committed(ctx context.Context, from, to string) ([]Change, error) {
	r.Project, r.Workdir = realPath(r.Project), realPath(r.Workdir)
	project, err := findCheckout(ctx, r.Project)
	if err != nil {
		return nil, err
	}
	repo, err := mustFind(ctx, r.Workdir)
	if err != nil {
		return nil, err
	}
	paths := append(r.controlPaths(project, r.Workdir, repo), r.Files...)
	paths = append(paths, repo.hooks, repo.lfsConfig())
	if dir := repo.launched(); dir != "" {
		paths = append(paths, dir)
	}
	for _, path := range paths {
		paths = append(paths, places(path)...) // a link can lead to a tracked file
	}
	var protect []string
	for _, p := range withContents(r.Protect) {
		protect = append(protect, ":(glob)"+p)
	}
	var out []Change
	for _, look := range []struct {
		kind  string
		specs []string
	}{{ChangeProtected, protect}, {ChangeControl, literal(repo, unique(paths))}} {
		if len(look.specs) == 0 {
			continue
		}
		args := append([]string{"diff", "--name-only", "-z", "--no-renames"}, betweenCommits...)
		names, err := git(ctx, r.Workdir, append(append(args, from, to, "--"), look.specs...)...)
		if err != nil {
			return nil, err
		}
		for name := range strings.SplitSeq(names, "\x00") {
			if name != "" {
				out = append(out, Change{look.kind, filepath.FromSlash(name)})
			}
		}
	}
	return out, nil
}
