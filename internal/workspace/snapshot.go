package workspace

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/mlloyd5/mola/internal/proc"
)

// Rules say what one agent call may not change. Directories are absolute.
type Rules struct {
	Project string   // the project directory
	State   string   // Mola's state directory, which is never compared
	Workdir string   // where the agent works
	Write   []string // directories the agent may change
	Frozen  []Frozen // where nothing may change
	// Control are files and directories relative to Project that no agent may
	// change. Empty also turns off the check of agent CLI settings, Git hooks
	// and Git config.
	Control []string
	// Protect are Git glob patterns, relative to Workdir and to each of Write.
	Protect []string
}

// Frozen is a directory in which nothing may change, except what is inside a
// directory the agent may write.
type Frozen struct {
	Dir   string
	Whole bool // everything in the checkout that holds Dir
	Refs  bool // the repository's branches and tags too
}

// Kinds of Change.
const (
	ChangeProtected = "protected"
	ChangeControl   = "control"
	ChangeFrozen    = "frozen"
)

// Change is something that differs from the snapshot, and the rule it breaks.
type Change struct{ Kind, Path string }

// Snapshot holds what Rules forbid changing, as it was when it was taken. It
// can't tell who made a change, only that there is one.
type Snapshot struct {
	plan   plan
	before state
}

// agentConfig names what the agent CLIs load from a directory: settings,
// hooks, MCP servers, skills. An agent that can edit these steers the next one.
var agentConfig = []string{".claude", ".codex", ".agents", ".agent", "_agents", "_agent", ".gemini", ".mcp.json"}

// maxHashed bounds how much of one file is read. Larger ones are compared by
// size and modification time.
const maxHashed = 32 << 20

// plan lists what to look at. It is made once, so a call that moves or breaks
// a repository can't change where Mola looks afterwards.
type plan struct {
	home    string   // paths in here are shown relative to it
	control []string // files and directories
	configs []string // Git config files
	works   []workTree
	frozen  []frozenTree
}

// workTree is a directory the agent works in, with the Git pathspecs of what
// it must leave alone there.
type workTree struct {
	dir              string
	repo             *checkout // nil outside Git
	control, protect []string
}

type frozenTree struct {
	repo       *checkout
	pathspecs  []string
	head, refs bool
}

// item is a file below a directory, or something else about a checkout.
type item struct{ root, name string }

type state struct {
	control, protected, frozen map[item]string
	heads                      map[string]string // commit by checkout
}

// Take records everything that r forbids changing.
func Take(ctx context.Context, r Rules) (*Snapshot, error) {
	p, err := r.plan(ctx)
	if err != nil {
		return nil, err
	}
	s := &Snapshot{plan: p}
	s.before, err = p.capture(ctx)
	return s, err
}

// Changes compares the workspace with the snapshot. Each path is listed once.
func (s *Snapshot) Changes(ctx context.Context) ([]Change, error) {
	after, err := s.plan.capture(ctx)
	if err != nil {
		return nil, err
	}
	control, protected := differ(s.before.control, after.control), differ(s.before.protected, after.protected)
	for _, w := range s.plan.works {
		if w.repo == nil {
			continue
		}
		old, now := s.before.heads[w.repo.root], after.heads[w.repo.root]
		c, err := w.committed(ctx, old, now, w.control, s.before.control)
		if err != nil {
			return nil, err
		}
		p, err := w.committed(ctx, old, now, w.protect, s.before.protected)
		if err != nil {
			return nil, err
		}
		control, protected = append(control, c...), append(protected, p...)
	}
	seen := map[string]bool{}
	var out []Change
	for _, group := range []struct {
		kind  string
		items []item
	}{{ChangeProtected, protected}, {ChangeControl, control}, {ChangeFrozen, differ(s.before.frozen, after.frozen)}} {
		for _, i := range group.items {
			if path := s.plan.show(i); !seen[path] {
				seen[path] = true
				out = append(out, Change{group.kind, path})
			}
		}
	}
	return out, nil
}

func (r Rules) plan(ctx context.Context) (plan, error) {
	r.Project, r.State, r.Workdir = realPath(r.Project), realPath(r.State), realPath(r.Workdir)
	r.Write = slices.Clone(r.Write)
	for i, dir := range r.Write {
		r.Write[i] = realPath(dir)
	}
	p := plan{home: r.Workdir}
	project, err := findCheckout(ctx, r.Project)
	if err != nil {
		return p, err
	}
	if len(r.Control) > 0 {
		p.addControl(project, r.controlPaths(project, r.Project, project))
	}
	for _, dir := range unique(append([]string{r.Workdir}, r.Write...)) {
		repo, err := findCheckout(ctx, dir)
		if err != nil {
			return p, err
		}
		if repo == nil && len(r.Protect) > 0 {
			return p, fmt.Errorf("protect works only in a Git repository, and %s is not in one", dir)
		}
		if repo != nil && dir == r.Workdir {
			p.home = repo.root
		}
		w := workTree{dir: dir, repo: repo}
		if len(r.Control) > 0 {
			paths := r.controlPaths(project, dir, repo)
			p.addControl(repo, paths)
			w.control = literal(repo, paths)
		}
		for _, pattern := range r.Protect {
			w.protect = append(w.protect, ":(glob)"+pattern)
		}
		if len(w.protect) > 0 {
			w.protect = append(w.protect, r.ignored(repo)...)
		}
		p.works = append(p.works, w)
	}
	for _, f := range r.Frozen {
		repo, err := findCheckout(ctx, realPath(f.Dir))
		if err != nil {
			return p, err
		}
		if repo != nil { // outside Git only control files are compared
			p.frozen = append(p.frozen, r.freeze(f, repo))
		}
	}
	return p, nil
}

func (r Rules) freeze(f Frozen, repo *checkout) frozenTree {
	t := frozenTree{repo: repo, pathspecs: []string{":(top)"}, head: true, refs: f.Refs}
	if !f.Whole {
		t.pathspecs = literal(repo, []string{realPath(f.Dir)})
	}
	t.pathspecs = append(t.pathspecs, r.ignored(repo)...)
	for _, dir := range r.Write {
		if !Within(repo.root, dir) {
			continue
		}
		t.pathspecs = append(t.pathspecs, exclude(repo, dir)...)
		t.head, t.refs = false, false // the agent may commit here
	}
	return t
}

// ignored leaves out what Mola writes itself, and Claude Code's worktrees,
// which are other checkouts.
func (r Rules) ignored(repo *checkout) []string {
	return append(exclude(repo, r.State), ":(top,exclude,glob)**/.claude/worktrees/**")
}

// controlPaths lists the control files that matter to an agent in dir: the
// project's own, if dir is in a checkout of the same repository, and the agent
// CLI settings from dir up to the top of its checkout.
func (r Rules) controlPaths(project *checkout, dir string, repo *checkout) []string {
	base := ""
	switch {
	case dir == r.Project:
		base = dir
	case project != nil && repo != nil && project.common == repo.common:
		base = filepath.Join(repo.root, project.prefix)
	}
	var out []string
	if base != "" {
		for _, c := range r.Control {
			if filepath.IsAbs(c) {
				out = append(out, c)
			} else {
				out = append(out, filepath.Join(base, c))
			}
		}
		out = append(out, agentConfigIn(base, repo)...)
	}
	return unique(append(out, agentConfigIn(dir, repo)...))
}

func agentConfigIn(dir string, repo *checkout) []string {
	home, _ := os.UserHomeDir()
	home = realPath(home)
	var out []string
	for {
		// In the home directory these hold the CLIs' own sessions and logs.
		if dir != home {
			for _, name := range agentConfig {
				out = append(out, filepath.Join(dir, name))
			}
		}
		if repo == nil || dir == repo.root || !Within(repo.root, dir) {
			return out
		}
		dir = filepath.Dir(dir)
	}
}

func (p *plan) addControl(repo *checkout, paths []string) {
	p.control = unique(append(p.control, paths...))
	if repo != nil {
		p.control = unique(append(p.control, filepath.Join(repo.common, "hooks"), repo.hooks))
		p.configs = unique(append(p.configs, filepath.Join(repo.common, "config"), filepath.Join(repo.gitDir, "config.worktree")))
	}
}

func (p plan) capture(ctx context.Context) (state, error) {
	s := state{control: map[item]string{}, protected: map[item]string{}, frozen: map[item]string{}, heads: map[string]string{}}
	for _, path := range p.control {
		if err := addTree(s.control, path); err != nil {
			return s, err
		}
	}
	for _, path := range p.configs {
		config, err := gitConfig(ctx, path)
		if err != nil {
			return s, err
		}
		s.control[item{"", path}] = config
	}
	for _, w := range p.works {
		if w.repo == nil {
			continue
		}
		var err error
		if s.heads[w.repo.root], err = headCommit(ctx, w.repo.root); err != nil {
			return s, err
		}
		if err = w.addProtected(ctx, s.protected); err != nil {
			return s, err
		}
	}
	for _, t := range p.frozen {
		if err := t.add(ctx, s.frozen); err != nil {
			return s, err
		}
	}
	return s, nil
}

// addProtected reads every protected file, including ones Git ignores. Git's
// own status can't be trusted here: an agent that can run Git can tell it to
// assume that a file is unchanged.
func (w workTree) addProtected(ctx context.Context, out map[item]string) error {
	if len(w.protect) == 0 {
		return nil
	}
	list, err := git(ctx, w.dir, append([]string{"ls-files", "-z", "--full-name", "--cached", "--others", "--"}, w.protect...)...)
	if err != nil {
		return err
	}
	for name := range strings.SplitSeq(list, "\x00") {
		if name == "" {
			continue
		}
		sum, err := fingerprint(filepath.Join(w.repo.root, name))
		if err != nil {
			return err
		}
		if sum != "" {
			out[item{w.repo.root, name}] = sum
		}
	}
	return nil
}

// committed lists the files that commits between old and now changed, unless
// they only saved what a file already held before the call.
func (w workTree) committed(ctx context.Context, old, now string, pathspecs []string, before map[item]string) ([]item, error) {
	if old == now || now == "" || len(pathspecs) == 0 {
		return nil, nil
	}
	if old == "" { // the first commit
		var err error
		if old, err = git(ctx, w.dir, "hash-object", "-t", "tree", "/dev/null"); err != nil {
			return nil, err
		}
	}
	list, err := git(ctx, w.dir, append([]string{"diff", "--name-only", "-z", "--no-ext-diff", "--no-textconv", "--no-renames", old, now, "--"}, pathspecs...)...)
	if err != nil {
		return nil, err
	}
	var out []item
	for name := range strings.SplitSeq(list, "\x00") {
		if name == "" {
			continue
		}
		saved, err := blobHash(ctx, w.dir, now+":"+name)
		if err != nil {
			return nil, err
		}
		if _, held, _ := strings.Cut(before[w.item(name, before)], ":"); held != saved {
			out = append(out, item{w.repo.root, name})
		}
	}
	return out, nil
}

// item finds a file of the checkout among the control files, which are keyed
// by absolute path, or the protected ones.
func (w workTree) item(name string, in map[item]string) item {
	abs := item{"", filepath.Join(w.repo.root, name)}
	if _, ok := in[abs]; ok {
		return abs
	}
	return item{w.repo.root, name}
}

// add records the uncommitted changes, with the content of each changed file.
// Content Git ignores, and files inside a new directory, are not compared.
func (t frozenTree) add(ctx context.Context, out map[item]string) error {
	root := t.repo.root
	status, err := git(ctx, root, append([]string{"status", "--porcelain=v1", "-z", "--no-renames", "--untracked-files=normal", "--ignore-submodules=none", "--"}, t.pathspecs...)...)
	if err != nil {
		return err
	}
	for entry := range strings.SplitSeq(status, "\x00") {
		if len(entry) < 4 {
			continue
		}
		name := entry[3:]
		sum, err := fingerprint(filepath.Join(root, name))
		if err != nil {
			return err
		}
		out[item{root, name}] = entry[:2] + sum
	}
	if t.head {
		// The branch as well as the commit, since two can share one commit.
		branch, _, err := tryGit(ctx, root, "symbolic-ref", "-q", "HEAD")
		if err != nil {
			return err
		}
		commit, err := headCommit(ctx, root)
		if err != nil {
			return err
		}
		out[item{root, "HEAD"}] = branch + commit
	}
	if !t.refs {
		return nil
	}
	refs, err := git(ctx, root, "for-each-ref", "--format=%(refname) %(objectname)")
	if err != nil {
		return err
	}
	for line := range strings.Lines(refs) {
		name, id, _ := strings.Cut(strings.TrimSpace(line), " ")
		if sharedRef(name) {
			continue
		}
		out[item{root, name}] = id
	}
	return nil
}

// sharedRef reports refs that change without anyone touching this checkout:
// Mola's own branches in other runs, and what an editor fetches.
func sharedRef(name string) bool {
	return strings.HasPrefix(name, "refs/heads/mola/") || strings.HasPrefix(name, "refs/remotes/") || strings.HasPrefix(name, "refs/prefetch/")
}

func (p plan) show(i item) string {
	if strings.HasPrefix(i.name, "refs/") || i.name == "HEAD" {
		if i.root == p.home {
			return i.name
		}
		return i.name + " of " + i.root
	}
	path := filepath.Join(i.root, i.name)
	if rel, err := filepath.Rel(p.home, path); err == nil && filepath.IsLocal(rel) {
		return rel
	}
	return path
}

// differ returns what was added, removed or changed.
func differ(before, after map[item]string) []item {
	var out []item
	for i, v := range before {
		if now, ok := after[i]; !ok || now != v {
			out = append(out, i)
		}
	}
	for i := range after {
		if _, ok := before[i]; !ok {
			out = append(out, i)
		}
	}
	slices.SortFunc(out, func(a, b item) int {
		return strings.Compare(a.root+"\x00"+a.name, b.root+"\x00"+b.name)
	})
	return out
}

// addTree records a file, or every file in a directory. A missing one leaves
// no entry, so creating it shows as a change.
func addTree(out map[item]string, path string) error {
	info, err := os.Lstat(path)
	if missing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		// Where it points matters, and so does what is there.
		if out[item{"", path}], err = fingerprint(path); err != nil {
			return err
		}
		if path, err = filepath.EvalSymlinks(path); missing(err) {
			return nil
		} else if err != nil {
			return err
		}
	}
	return filepath.WalkDir(path, func(file string, d fs.DirEntry, err error) error {
		if missing(err) {
			return nil // removed while we looked
		}
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "worktrees" && filepath.Base(filepath.Dir(file)) == ".claude" {
				return fs.SkipDir
			}
			return nil
		}
		sum, err := fingerprint(file)
		if err == nil && sum != "" {
			out[item{"", file}] = sum
		}
		return err
	})
}

// fingerprint sums up one file as its kind, a colon and a hash of what it
// holds. It is empty for a missing file and for a directory.
func fingerprint(path string) (string, error) {
	info, err := os.Lstat(path)
	if missing(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	switch {
	case info.IsDir():
		return "", nil
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(path)
		return "link:" + hash([]byte(target)), err
	case !info.Mode().IsRegular():
		return "other:" + info.Mode().String(), nil
	case info.Size() > maxHashed:
		return fmt.Sprintf("large:%d %d", info.Size(), info.ModTime().UnixNano()), nil
	}
	data, err := os.ReadFile(path)
	if missing(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%t:%s", info.Mode()&0o111 != 0, hash(data)), nil
}

func hash(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

// missing also covers a path below something that is no longer a directory.
func missing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// checkout is one working tree of a Git repository. The paths are real ones.
type checkout struct {
	root, prefix string // prefix is the inspected directory below root
	common       string // the Git directory shared by all its working trees
	gitDir       string
	hooks        string // where Git looks for hooks, which config can change
}

// findCheckout returns nil if dir isn't in a Git working tree.
func findCheckout(ctx context.Context, dir string) (*checkout, error) {
	out, message, err := tryGit(ctx, dir, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir", "--git-dir", "--git-path", "hooks")
	if err != nil || strings.Contains(message, "not a git repository") {
		return nil, err
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if message != "" || len(lines) != 4 {
		return nil, fmt.Errorf("git can't describe %s: %s%s", dir, message, out)
	}
	c := &checkout{root: realPath(lines[0]), common: realPath(lines[1]), gitDir: realPath(lines[2]), hooks: realPath(lines[3])}
	c.prefix, err = filepath.Rel(c.root, realPath(dir))
	return c, err
}

// InGit reports whether dir is in a Git working tree.
func InGit(ctx context.Context, dir string) (bool, error) {
	c, err := findCheckout(ctx, dir)
	return c != nil, err
}

func headCommit(ctx context.Context, dir string) (string, error) {
	commit, _, err := tryGit(ctx, dir, "rev-parse", "-q", "--verify", "HEAD^{commit}")
	return strings.TrimSpace(commit), err // empty before the first commit
}

// blobHash hashes a file in a commit the way fingerprint does. It is empty if
// the commit doesn't have the file.
func blobHash(ctx context.Context, dir, name string) (string, error) {
	data, message, err := tryGit(ctx, dir, "cat-file", "blob", name)
	if err != nil || message != "" {
		return "", err
	}
	return hash([]byte(data)), nil
}

// gitConfig returns the settings in one config file, without what Git and
// Worktrunk record about each branch: creating or pushing one is not a change
// of configuration.
func gitConfig(ctx context.Context, path string) (string, error) {
	if _, err := os.Lstat(path); missing(err) {
		return "", nil
	}
	list, message, err := tryGit(ctx, filepath.Dir(path), "config", "--file", path, "--list", "-z")
	if err != nil {
		return "", err
	}
	if message != "" { // unreadable as config, so compare it as it is
		return fingerprint(path)
	}
	var kept []string
	for entry := range strings.SplitSeq(list, "\x00") {
		if !strings.HasPrefix(entry, "branch.") && !strings.HasPrefix(entry, "worktrunk.") {
			kept = append(kept, entry)
		}
	}
	return hash([]byte(strings.Join(kept, "\x00"))), nil
}

// tryGit runs Git and returns its output or, if it failed, its message. The
// agent may have changed the repository's config, so Git is told not to start
// a file monitor from there, and to leave the index alone.
func tryGit(ctx context.Context, dir string, args ...string) (out, message string, err error) {
	args = append([]string{"--no-optional-locks", "-c", "core.fsmonitor=false"}, args...)
	r, err := proc.Run(ctx, proc.Cmd{Name: Git, Args: args, Dir: dir, Env: []string{"LC_ALL=C"}, Timeout: 2 * time.Minute})
	if err != nil {
		return "", "", fmt.Errorf("git in %s: %w", dir, err)
	}
	if r.ExitCode != 0 {
		if message = strings.TrimSpace(r.Stderr); message == "" {
			message = fmt.Sprintf("git exited %d", r.ExitCode)
		}
		return "", message, nil
	}
	return r.Stdout, "", nil
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	out, message, err := tryGit(ctx, dir, args...)
	if err == nil && message != "" {
		err = fmt.Errorf("git %s in %s: %s", args[0], dir, message)
	}
	return strings.TrimRight(out, "\n"), err
}

// literal turns the paths inside repo into pathspecs.
func literal(repo *checkout, paths []string) []string {
	if repo == nil {
		return nil
	}
	var out []string
	for _, path := range paths {
		if rel, err := filepath.Rel(repo.root, path); err == nil && rel == "." {
			out = append(out, ":(top)")
		} else if err == nil && filepath.IsLocal(rel) {
			out = append(out, ":(top,literal)"+filepath.ToSlash(rel))
		}
	}
	return out
}

func exclude(repo *checkout, dir string) []string {
	rel, err := filepath.Rel(repo.root, dir)
	switch {
	case err != nil || !filepath.IsLocal(rel):
		return nil
	case rel == ".":
		return []string{":(top,exclude)"}
	}
	return []string{":(top,exclude,literal)" + filepath.ToSlash(rel)}
}

// Within reports whether path is dir or inside it, following symlinks.
func Within(dir, path string) bool {
	rel, err := filepath.Rel(realPath(dir), realPath(path))
	return err == nil && filepath.IsLocal(rel)
}

// realPath resolves symlinks. For a path that doesn't exist yet, it resolves
// the part that does.
func realPath(path string) string {
	path = filepath.Clean(path)
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	if parent := filepath.Dir(path); parent != path {
		return filepath.Join(realPath(parent), filepath.Base(path))
	}
	return path
}

func unique(paths []string) []string {
	var out []string
	for _, path := range paths {
		if !slices.Contains(out, path) {
			out = append(out, path)
		}
	}
	return out
}
