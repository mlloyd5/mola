package workspace

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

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
// directory the agent may write. It can itself be inside such a directory.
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
	kept   []kept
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
	rules   Rules
	home    string   // paths in here are shown relative to it
	control []string // files and directories
	configs []string // Git config files
	works   []workTree
	frozen  []frozenTree
	bases   map[string]string // the commits of checkouts the agent may commit in
}

// workTree is a directory the agent works in.
type workTree struct {
	dir     string
	repo    *checkout // nil outside Git
	control []string  // Git pathspecs of the control files there
}

// item is a file, or something else about the checkout at root.
type item struct{ root, name string }

// state is what the snapshot compares: the content of files, and of frozen
// checkouts also what Git says about them.
type state struct {
	control, protected *tree
	frozen             map[item]string
	scopes             []scope           // where files are protected
	absent             map[string]string // submodules there that aren't checked out
	listed             []listed
}

// Take records everything that r forbids changing.
func Take(ctx context.Context, r Rules) (*Snapshot, error) {
	p, err := r.plan(ctx)
	if err != nil {
		return nil, err
	}
	s := &Snapshot{plan: p}
	if s.before, err = p.capture(ctx); err != nil {
		return nil, err
	}
	return s, s.keep(ctx)
}

// keep records what the index and the next commit may have.
func (s *Snapshot) keep(ctx context.Context) error {
	leaveOut := func(repo *checkout) []string { return append(exclude(repo, s.plan.rules.State), otherCheckouts) }
	var scopes []scope
	for _, w := range s.plan.works {
		if specs := append(w.control, literal(w.repo, s.before.control.links)...); len(w.control) > 0 {
			scopes = append(scopes, scope{kind: ChangeControl, repo: w.repo, dir: w.dir, specs: append(specs, leaveOut(w.repo)...)})
		}
	}
	for _, p := range s.before.scopes {
		p.specs = append(p.specs, literal(p.repo, s.before.protected.links)...)
		scopes = append(scopes, p)
	}
	for _, sc := range scopes {
		k, err := sc.keep(ctx, nil)
		if err != nil {
			return err
		}
		if sc.kind == ChangeProtected {
			if k.ignore, err = readIgnoreRules(ctx, sc.repo, leaveOut(sc.repo)); err != nil {
				return err
			}
		}
		s.kept = append(s.kept, k)
	}
	for _, l := range s.before.listed {
		k, err := scope{kind: ChangeFrozen, repo: l.repo, dir: l.repo.root, specs: l.specs}.keep(ctx, l.names)
		if err != nil {
			return err
		}
		s.kept = append(s.kept, k)
	}
	return nil
}

// Changes compares the workspace with the snapshot. Each path is listed once.
func (s *Snapshot) Changes(ctx context.Context) ([]Change, error) {
	after, err := s.plan.capture(ctx)
	if err != nil {
		return nil, err
	}
	protected, err := s.unexpected(ctx, differ(s.before.protected.files, after.protected.files))
	if err != nil {
		return nil, err
	}
	found := map[string][]item{
		ChangeProtected: protected,
		ChangeControl:   differ(s.before.control.files, after.control.files),
		ChangeFrozen:    differ(s.before.frozen, after.frozen),
	}
	for _, k := range s.kept {
		more, err := k.changed(ctx)
		if err != nil {
			return nil, err
		}
		found[k.kind] = append(found[k.kind], more...)
	}
	seen := map[string]bool{}
	var out []Change
	for _, kind := range []string{ChangeProtected, ChangeControl, ChangeFrozen} {
		var paths []string
		for _, i := range found[kind] {
			paths = append(paths, s.plan.show(i))
		}
		slices.Sort(paths)
		for _, path := range paths {
			if !seen[path] {
				seen[path] = true
				out = append(out, Change{kind, path})
			}
		}
	}
	return out, nil
}

// unexpected drops new files that match a protect pattern but come from
// setting up a checkout: ones that Git already ignored before the call, such
// as installed dependencies, and a submodule as it was recorded.
func (s *Snapshot) unexpected(ctx context.Context, changes []item) ([]item, error) {
	expected := map[item]bool{}
	isNew := func(i item) bool { _, old := s.before.protected.files[i]; return !old }
	for _, k := range s.kept {
		if k.ignore == nil {
			continue
		}
		var names []string
		for _, i := range changes {
			if rel, err := filepath.Rel(k.repo.root, i.name); err == nil && filepath.IsLocal(rel) && isNew(i) {
				names = append(names, filepath.ToSlash(rel))
			}
		}
		ignored, err := k.ignore.ignored(ctx, names)
		if err != nil {
			return nil, err
		}
		for name := range ignored {
			expected[k.repo.file(name)] = true
		}
	}
	for path, commit := range s.before.absent {
		added := slices.DeleteFunc(slices.Clone(changes), func(i item) bool { return !below(path, i.name) || !isNew(i) })
		if len(added) == 0 {
			continue
		}
		edited, err := editedSince(ctx, path, commit)
		if err != nil {
			return nil, err
		}
		for _, i := range added {
			if !slices.ContainsFunc(edited, func(dir string) bool { return below(dir, i.name) }) {
				expected[i] = true
			}
		}
	}
	return slices.DeleteFunc(changes, func(i item) bool { return expected[i] }), nil
}

// editedSince lists the files and directories in a submodule that aren't as
// commit has them. If there is no telling, that is all of it.
func editedSince(ctx context.Context, path, commit string) ([]string, error) {
	repo, err := checkoutAt(ctx, path)
	if err != nil || repo == nil {
		return []string{path}, err
	}
	if _, message, err := tryGit(ctx, path, "rev-parse", "-q", "--verify", commit+"^{commit}"); err != nil || message != "" {
		return []string{path}, err
	}
	t := frozenTree{repo: repo, commits: true, base: commit}
	entries, err := lsFiles(ctx, path, []string{"--others", "--exclude-standard"}, t.specs())
	if err != nil {
		return nil, err
	}
	names, err := t.addSince(ctx, entries, map[item]string{})
	for i, name := range names {
		names[i] = filepath.Join(path, name)
	}
	return names, err
}

func (r Rules) plan(ctx context.Context) (plan, error) {
	r.Project, r.State, r.Workdir = realPath(r.Project), realPath(r.State), realPath(r.Workdir)
	r.Write = slices.Clone(r.Write)
	for i, dir := range r.Write {
		r.Write[i] = realPath(dir)
	}
	p := plan{rules: r, home: r.Workdir, bases: map[string]string{}}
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
		if repo != nil && slices.Contains(r.Write, dir) {
			if p.bases[repo.root], err = headCommit(ctx, repo.root); err != nil {
				return p, err
			}
		}
		if len(r.Control) > 0 {
			paths := r.controlPaths(project, dir, repo)
			p.addControl(repo, paths)
			w.control = literal(repo, paths)
		}
		p.works = append(p.works, w)
	}
	for _, f := range r.Frozen {
		repo, err := findCheckout(ctx, realPath(f.Dir))
		if err != nil {
			return p, err
		}
		if repo == nil { // outside Git only control files are compared
			continue
		}
		// Refs belong to the repository. In a worktree that Mola made, other
		// agents and the owner make branches that this one has no part in.
		if work := p.works[0].repo; work != nil && work.common == repo.common && Within(r.State, r.Workdir) {
			f.Refs = false
		}
		p.addControl(repo, nil)
		p.frozen = append(p.frozen, r.freeze(f, repo, p.bases))
	}
	return p, nil
}

// otherCheckouts leaves out Claude Code's worktrees, where others work.
const otherCheckouts = ":(top,exclude,glob)**/.claude/worktrees/**"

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
			out = append(out, trueCase(filepath.Join(base, c)))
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
		p.control = unique(append(append(p.control, filepath.Join(repo.common, "hooks"), repo.hooks), repo.info()...))
		p.configs = unique(append(p.configs, filepath.Join(repo.common, "config"), filepath.Join(repo.gitDir, "config.worktree")))
	}
}

func (p plan) capture(ctx context.Context) (state, error) {
	s := state{control: newTree(), protected: newTree(), frozen: map[item]string{}, absent: map[string]string{}}
	for _, path := range p.control {
		if err := s.control.add(path); err != nil {
			return s, err
		}
	}
	for _, path := range p.configs {
		config, err := gitConfig(ctx, path)
		if err != nil {
			return s, err
		}
		s.control.files[item{"", path}] = config
	}
	for _, w := range p.works {
		if len(p.rules.Protect) == 0 {
			break
		}
		scopes, absent, err := p.rules.protected(ctx, w.repo, w.dir, p.rules.Protect)
		if err != nil {
			return s, err
		}
		s.scopes = append(s.scopes, scopes...)
		maps.Copy(s.absent, absent)
	}
	for _, sc := range s.scopes {
		if err := sc.read(ctx, s.protected); err != nil {
			return s, err
		}
	}
	for _, t := range p.frozen {
		touched, err := t.add(ctx, p.bases, s.frozen)
		if err != nil {
			return s, err
		}
		s.listed = append(s.listed, touched...)
	}
	return s, nil
}

// read adds every file of a scope, including ones Git ignores. Git's own
// status can't be trusted here: an agent that can run Git can tell it to
// assume that a file is unchanged.
func (s scope) read(ctx context.Context, out *tree) error {
	entries, err := lsFiles(ctx, s.dir, []string{"--others"}, s.specs)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := out.addFile(filepath.Join(s.repo.root, e.name)); err != nil {
			return err
		}
	}
	return nil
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

// tree holds the content of files, and of what the links among them lead to.
type tree struct {
	files map[item]string
	links []string // what links lead to
}

func newTree() *tree { return &tree{files: map[item]string{}} }

// add records a file, or every file in a directory. A missing one leaves no
// entry, so creating it shows as a change.
func (t *tree) add(path string) error {
	info, err := os.Lstat(path)
	if missing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return t.addFile(path)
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
		return t.addFile(file)
	})
}

// addFile records a file. Where a link points matters, and so does what is
// there: editing a script that a Git hook links to changes the hook.
func (t *tree) addFile(path string) error {
	sum, err := fingerprint(path)
	if err != nil || sum == "" {
		return err
	}
	t.files[item{"", path}] = sum
	if !strings.HasPrefix(sum, "link:") {
		return nil
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil // it leads nowhere, or in a circle
	}
	target = trueCase(target)
	// A link to a directory around itself would make everything there count.
	if slices.Contains(t.links, target) || below(target, path) {
		return nil
	}
	t.links = append(t.links, target)
	return t.add(target)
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
	format       string // of object IDs: sha1 or sha256
}

// info lists the files that can hide others from Git, or change how it reads
// them, without being part of the checkout.
func (c *checkout) info() []string {
	return []string{filepath.Join(c.common, "info", "exclude"), filepath.Join(c.common, "info", "attributes")}
}

func (c *checkout) file(name string) item { return item{"", filepath.Join(c.root, name)} }

// findCheckout returns nil if dir isn't in a Git working tree.
func findCheckout(ctx context.Context, dir string) (*checkout, error) {
	out, message, err := tryGit(ctx, dir, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir", "--git-dir", "--git-path", "hooks", "--show-object-format")
	if err != nil || strings.Contains(message, "not a git repository") {
		return nil, err
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if message != "" || len(lines) != 5 {
		return nil, fmt.Errorf("git can't describe %s: %s%s", dir, message, out)
	}
	c := &checkout{root: realPath(lines[0]), common: realPath(lines[1]), gitDir: realPath(lines[2]), hooks: realPath(lines[3]), format: lines[4]}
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

// tryGit runs Git and returns its output or, if it failed, its message.
func tryGit(ctx context.Context, dir string, args ...string) (out, message string, err error) {
	return runGit(ctx, dir, "", args...)
}

// runGit is tryGit with something to read on stdin. The agent may have changed
// the repository, so Git is told not to start a file monitor from its config,
// not to show one commit in place of another, and to leave the index alone.
func runGit(ctx context.Context, dir, stdin string, args ...string) (out, message string, err error) {
	args = append([]string{"--no-optional-locks", "--no-replace-objects", "-c", "core.fsmonitor=false"}, args...)
	r, err := proc.Run(ctx, proc.Cmd{Name: Git, Args: args, Dir: dir, Env: []string{"LC_ALL=C"}, Stdin: strings.NewReader(stdin), Timeout: 2 * time.Minute})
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
	return below(realPath(dir), realPath(path))
}

// Top returns the top of the Git working tree that holds dir, or dir itself if
// there is none. It only looks for .git, so dir needn't exist.
func Top(dir string) string {
	dir = realPath(dir)
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		if d == filepath.Dir(d) {
			return dir
		}
	}
}

// below is Within for real paths.
func below(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

// realPath resolves symlinks and spells names as they are on disk, since Git
// does too and its paths are compared with these. For a path that doesn't
// exist yet, it resolves the part that does.
func realPath(path string) string {
	path = filepath.Clean(path)
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return trueCase(real)
	}
	if parent := filepath.Dir(path); parent != path {
		return filepath.Join(realPath(parent), filepath.Base(path))
	}
	return path
}

// trueCase corrects upper and lower case where the disk ignores it, as macOS
// does by default.
func trueCase(path string) string {
	parent, name := filepath.Dir(path), filepath.Base(path)
	if parent == path {
		return path
	}
	dir := trueCase(parent)
	info, err := os.Lstat(path)
	swapped := swapCase(name)
	if err != nil || swapped == name {
		return filepath.Join(dir, name)
	}
	if other, err := os.Lstat(filepath.Join(parent, swapped)); err != nil || !os.SameFile(info, other) {
		return filepath.Join(dir, name) // the disk tells them apart
	}
	entries, _ := os.ReadDir(parent)
	for _, e := range entries {
		if strings.EqualFold(e.Name(), name) {
			return filepath.Join(dir, e.Name())
		}
	}
	return filepath.Join(dir, name)
}

func swapCase(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsUpper(r) {
			return unicode.ToLower(r)
		}
		return unicode.ToUpper(r)
	}, s)
}

func unique(paths []string) []string {
	seen := make(map[string]bool, len(paths))
	var out []string
	for _, path := range paths {
		if !seen[path] {
			seen[path] = true
			out = append(out, path)
		}
	}
	return out
}
