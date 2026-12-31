package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/proc"
	"github.com/mlloyd5/mola/internal/secret"
)

// This file is for work that leaves the computer. What is pushed can't be taken
// back, so whatever isn't clear is an error here.

// Remote is what Git's config says about origin, and about how Git merges.
type Remote struct {
	Fetch, Push string // "" if there is no origin
	Config      string // all that Git's config has about origin and about addresses
	Drivers     string // the programs that merge files
}

// Origin reads Remote in the checkout that holds dir.
func Origin(ctx context.Context, dir string) (r Remote, err error) {
	list, err := git(ctx, dir, "config", "--list", "--includes", "-z")
	if err != nil {
		return r, err
	}
	var about, drivers []string
	has := false
	for entry := range strings.SplitSeq(list, "\x00") {
		key, _, _ := strings.Cut(entry, "\n")
		has = has || key == "remote.origin.url"
		switch {
		case key == "remote.origin.gh-resolved": // a note of gh for itself
		case strings.HasPrefix(key, "remote.origin."), strings.HasPrefix(key, "url."):
			about = append(about, entry) // such as the program at the other end
		case strings.HasPrefix(key, "merge.") && strings.HasSuffix(key, ".driver"):
			drivers = append(drivers, entry)
		}
	}
	r.Config, r.Drivers = strings.Join(about, "\x00"), strings.Join(drivers, "\x00")
	if !has {
		return r, nil
	}
	if r.Fetch, err = git(ctx, dir, "remote", "get-url", "origin"); err != nil {
		return r, err
	}
	if r.Push, err = git(ctx, dir, "remote", "get-url", "--push", "--all", "origin"); err == nil && strings.Contains(r.Push, "\n") {
		err = errors.New("origin has more than one address to push to")
	}
	return r, err
}

// Network is the Git that talks to origin and makes commits. Unlike the one that
// only looks, it runs as the owner's own would: from the project's directory,
// with the owner's hooks and logins. Of the settings that name programs, only
// those count that Trust knew before the first agent with limits.
type Network struct {
	Dir     string
	Trust   *Trust
	Timeout time.Duration // of each command
}

// env turns off the programs that Trust doesn't know.
func (n Network) env(ctx context.Context) ([]string, error) {
	ctx = n.Trust.Begin(ctx, false, n.Dir)
	c, err := mustFind(ctx, n.Dir)
	if err != nil {
		return nil, err
	}
	env, _, err := c.overrides(ctx, "clean")
	return env, err
}

func (n Network) run(ctx context.Context, stdin string, args ...string) (string, error) {
	env, err := n.env(ctx)
	if err != nil {
		return "", err
	}
	r, err := proc.Run(ctx, proc.Cmd{Name: Git, Args: args, Dir: n.Dir, Env: append(env, "GIT_TERMINAL_PROMPT=0", "LC_ALL=C"),
		Stdin: strings.NewReader(stdin), Timeout: n.Timeout})
	what := args[slices.IndexFunc(args, func(a string) bool { return !strings.HasPrefix(a, "-") && !strings.Contains(a, "=") })]
	switch {
	case err != nil:
		return "", fmt.Errorf("git %s: %w", what, err)
	case r.ExitCode != 0:
		return "", fmt.Errorf("git %s: %s", what, oneLine(r.Stderr))
	}
	return strings.TrimRight(r.Stdout, "\n"), nil
}

func oneLine(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 500 {
		text = text[:500] + "…"
	}
	return text
}

// DefaultBranch asks origin for the name of its default branch.
func (n Network) DefaultBranch(ctx context.Context) (string, error) {
	out, err := n.run(ctx, "", "ls-remote", "--symref", "origin", "HEAD")
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(out) {
		if name, ok := strings.CutPrefix(line, "ref: refs/heads/"); ok {
			name, _, _ = strings.Cut(name, "\t")
			return name, nil
		}
	}
	return "", errors.New("origin has no default branch")
}

// Fetch brings refs/remotes/origin/branch up to date and returns its commit. It
// takes no tags: they would look like a change to an agent that is at work.
func (n Network) Fetch(ctx context.Context, branch string) (string, error) {
	ref := "refs/remotes/origin/" + branch
	if _, err := n.run(ctx, "", "fetch", "--quiet", "--no-tags", "--no-prune", "--no-recurse-submodules", "origin", "+refs/heads/"+branch+":"+ref); err != nil {
		return "", err
	}
	return git(ctx, n.Dir, "rev-parse", "--verify", ref+"^{commit}")
}

// Push makes commit the tip of branch on origin, if that is a fast-forward.
func (n Network) Push(ctx context.Context, commit, branch string) error {
	_, err := n.run(ctx, "", "push", "--quiet", "--no-follow-tags", "--recurse-submodules=no", "origin", commit+":refs/heads/"+branch)
	return err
}

// Has reports whether branch on origin has commit, for after a push that seems
// to have failed.
func (n Network) Has(ctx context.Context, commit, branch string) (bool, error) {
	out, err := n.run(ctx, "", "ls-remote", "origin", "refs/heads/"+branch)
	if err != nil || out == "" {
		return false, err
	}
	if strings.HasPrefix(out, commit+"\t") {
		return true, nil
	}
	tip, err := n.Fetch(ctx, branch)
	if err != nil {
		return false, err
	}
	return Contains(ctx, n.Dir, tip, commit)
}

// MergeCommit records tree as the merge of parents and returns the commit. No
// branch or checkout changes.
func (n Network) MergeCommit(ctx context.Context, tree, message string, parents ...string) (string, error) {
	// Git would make up an address from the name of the computer.
	args := []string{"-c", "user.useConfigOnly=true", "commit-tree", tree}
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	// git commit-tree doesn't look at this setting itself.
	if sign, _, err := tryGit(ctx, n.Dir, "config", "--type=bool", "commit.gpgSign"); err != nil {
		return "", err
	} else if sign == "true\n" {
		args = append(args, "-S")
	}
	out, err := n.run(ctx, message, args...)
	if err != nil {
		return "", fmt.Errorf("make the merge commit: %w; it needs user.name and user.email in your Git config", err)
	}
	return out, nil
}

// MergeTree merges two commits without a checkout. With conflicts, it returns
// the files that have them and no tree.
func (n Network) MergeTree(ctx context.Context, ours, theirs string) (tree string, conflicts []string, err error) {
	env, err := n.env(ctx)
	if err != nil {
		return "", nil, err
	}
	r, err := proc.Run(ctx, reading(n.Dir, env, "merge-tree", "--write-tree", "--name-only", "--no-messages", ours, theirs))
	if err != nil {
		return "", nil, err
	}
	lines := strings.Split(strings.TrimSpace(r.Stdout), "\n")
	switch {
	case r.ExitCode == 0 && len(lines) == 1:
		return lines[0], nil, nil
	case r.ExitCode == 1 && len(lines) > 1:
		return "", lines[1:], nil
	}
	return "", nil, fmt.Errorf("git merge-tree: %s", oneLine(r.Stderr))
}

// Tree returns the ID of all that commit holds.
func Tree(ctx context.Context, dir, commit string) (string, error) {
	return git(ctx, dir, "rev-parse", "--verify", commit+"^{tree}")
}

// Outgoing lists the files that the commits which commit has and base doesn't
// touch, each by itself: what one adds and the next removes gets out as well.
func Outgoing(ctx context.Context, dir, base, commit string) ([]string, error) {
	out, err := outgoing(ctx, dir, base, commit, "--format=", "--name-only", "-z")
	if err != nil {
		return nil, err
	}
	var names []string
	for name := range strings.SplitSeq(out, "\x00") {
		if name = strings.Trim(name, "\n"); name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names, nil
}

func outgoing(ctx context.Context, dir, base, commit string, flags ...string) (string, error) {
	args := append([]string{"log", "-m", "--no-notes", "--no-show-signature", "--no-mailmap", "--no-renames"}, betweenCommits...)
	args = append(append(args, flags...), base+".."+commit, "--")
	// What -m shows depends on this.
	return limited(ctx, "git log", reading(dir, []string{gitConfig("log.diffMerges=separate")}, args...))
}

// CheckOutgoing refuses commits that hold a likely credential, in their
// messages, their changes or the names of their files.
func CheckOutgoing(ctx context.Context, dir, base, commit string, scan *secret.Scanner) error {
	names, err := Outgoing(ctx, dir, base, commit)
	if err != nil {
		return err
	}
	if i := slices.IndexFunc(names, sensitive); i >= 0 {
		return fmt.Errorf("a commit has the sensitive path %q", names[i])
	}
	text, err := outgoing(ctx, dir, base, commit, "--format=commit %H%n%an <%ae>%n%cn <%ce>%n%B", "-p", "--full-index")
	if err != nil {
		return err
	}
	if kind, file := findInPatch(text, scan); kind != "" {
		return fmt.Errorf("a commit has %s, in its message or in %s", kind, strings.Replace(file, "patch header", "its first file", 1))
	}
	return nil
}

// Subjects says how many commits commit has that base doesn't, and what the
// newest of them are called.
func Subjects(ctx context.Context, dir, base, commit string) (n int, subjects []string, err error) {
	out, err := git(ctx, dir, "rev-list", "--count", base+".."+commit)
	if err == nil {
		n, err = strconv.Atoi(out)
	}
	if err != nil || n == 0 {
		return n, nil, err
	}
	out, err = git(ctx, dir, "log", "--format=%s", "--max-count=5", base+".."+commit, "--")
	return n, strings.Split(out, "\n"), err
}

// UnpushedText says why Mola delivers nothing while a checkout is ahead of branch
// on origin.
func UnpushedText(branch string, n int, subjects []string) string {
	commits := "commits"
	if n == 1 {
		commits = "commit"
	}
	list := strings.Join(subjects, "; ")
	if n > len(subjects) {
		list += "; …"
	}
	return fmt.Sprintf("%s has %d %s that origin doesn't (%s); push them first", branch, n, commits, list)
}

// Unpushed is Subjects for the checkout that holds dir, compared with what it
// knows of origin's default branch. It asks nobody, so branch is "" if the
// checkout has no such branch, and all of it can be old.
func Unpushed(ctx context.Context, dir string) (branch string, n int, subjects []string, err error) {
	const origin = "refs/remotes/origin/"
	ref, _, err := tryGit(ctx, dir, "symbolic-ref", "-q", origin+"HEAD")
	if err == nil && ref == "" { // git init with git remote add leaves it out
		var at string
		if at, _, err = tryGit(ctx, dir, "symbolic-ref", "-q", "--short", "HEAD"); at != "" {
			ref = origin + at
		}
	}
	ref = strings.TrimSpace(ref)
	if err != nil || ref == "" {
		return "", 0, nil, err
	}
	if tip, _, err := tryGit(ctx, dir, "rev-parse", "-q", "--verify", ref+"^{commit}"); err != nil || tip == "" {
		return "", 0, nil, err
	}
	n, subjects, err = Subjects(ctx, dir, ref, "HEAD")
	return strings.TrimPrefix(ref, origin), n, subjects, err
}

// Temporary makes a worktree of commit at root, for a look at what is in no other
// checkout. It has no branch, and Git's hooks don't run.
func Temporary(ctx context.Context, repo, root, commit string, trust *Trust) (*Checkout, error) {
	source, err := mustFind(ctx, repo)
	if err != nil {
		return nil, err
	}
	w := &Checkout{Backend: Git, Repo: source.root, Root: root, Dir: root, Base: commit, trust: trust, common: source.common}
	env, _, err := source.overrides(trust.Begin(ctx, false), "smudge")
	if err != nil {
		return nil, err
	}
	if _, err := commandWith(ctx, source.root, quiet(env), Git, "worktree", "add", "--detach", "--no-checkout", root, commit); err != nil {
		return nil, err
	}
	return w, w.fill(ctx, nil, func(env []string) error {
		_, err := commandWith(ctx, root, env, Git, "reset", "--hard", "--quiet", "--no-recurse-submodules")
		return err
	})
}

// Discard removes what Temporary made, with all that was left in it.
func (w *Checkout) Discard(ctx context.Context) error { return w.remove(ctx, "--force") }

// OnBranch returns the commit of a worktree that Mola made, or an error if the
// worktree has left its branch.
func (w *Checkout) OnBranch(ctx context.Context) (string, error) { return w.head(ctx) }

// FastForward moves the checkout that holds dir on to commit, which is on branch.
// why says what is in the way, if it can't be done now. Nothing of the owner's is
// overwritten or put aside, also no file that Git ignores.
func FastForward(ctx context.Context, dir, branch, commit string) (why string, err error) {
	c, err := mustFind(ctx, dir)
	if err != nil {
		return "", err
	}
	at, _, err := tryGit(ctx, c.root, "symbolic-ref", "-q", "HEAD")
	if err != nil {
		return "", err
	}
	if at = strings.TrimSpace(at); at != "refs/heads/"+branch {
		if at = strings.TrimPrefix(at, "refs/heads/"); at == "" {
			at = "no branch"
		}
		return fmt.Sprintf("it is on %s, not on %s", at, branch), nil
	}
	// Git would leave them at their old commit, and the checkout dirty.
	for _, tree := range []string{"HEAD", commit} {
		files, err := git(ctx, c.root, "ls-tree", "-r", "-z", "--full-tree", tree)
		if err != nil {
			return "", err
		}
		if strings.HasPrefix(files, submoduleMode+" ") || strings.Contains(files, "\x00"+submoduleMode+" ") {
			return "it has submodules, so update it yourself with git pull", nil
		}
	}
	r, err := proc.Run(ctx, proc.Cmd{Name: Git, Args: []string{"merge", "--ff-only", "--no-overwrite-ignore", "--no-autostash", "--quiet", commit}, Dir: c.root,
		Env: []string{"GIT_TERMINAL_PROMPT=0", "LC_ALL=C"}, Timeout: 2 * time.Minute})
	if err != nil {
		return "", err
	}
	if r.ExitCode != 0 {
		return "git merge --ff-only: " + oneLine(r.Stderr), nil
	}
	return "", nil
}

// CanMergeTree says what is wrong if the installed Git is too old for MergeTree.
func CanMergeTree(ctx context.Context) error {
	r, err := proc.Run(ctx, proc.Cmd{Name: Git, Args: []string{"version"}, Dir: os.TempDir(), Timeout: time.Minute})
	if err != nil {
		return err
	}
	return newEnough(r.Stdout)
}

func newEnough(version string) error {
	var major, minor int
	fields := strings.Fields(version)
	if len(fields) < 3 {
		return fmt.Errorf("git version says %q", strings.TrimSpace(version))
	}
	if n, _ := fmt.Sscanf(fields[2], "%d.%d", &major, &minor); n != 2 || major < 2 || major == 2 && minor < 38 {
		return fmt.Errorf("autonomy.deliver: merge needs Git 2.38 or newer, and this is %s", fields[2])
	}
	return nil
}

// In returns dir as a path in w, a worktree that holds it, or ok false.
func (w *Checkout) In(dir string) (rel string, ok bool) {
	rel, err := filepath.Rel(realPath(w.Root), realPath(dir))
	return rel, err == nil && filepath.IsLocal(rel)
}
