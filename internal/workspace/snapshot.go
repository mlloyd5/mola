package workspace

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/mlloyd5/mola/internal/proc"
	"github.com/mlloyd5/mola/internal/secret"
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
	// Files are control files wherever they are, as absolute paths. They count
	// only together with Control.
	Files []string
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
	plan    plan
	trusted trusted
	before  state
	kept    []kept
	lfs     map[item]lfsWrites // the hooks that Git LFS may write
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
	home    string              // paths in here are shown relative to it
	control []string            // files and directories
	repos   []*checkout         // whose Git config and place must stay
	sources map[string][]string // for hooks in a checkout, where an install put them before
	works   []workTree
	frozen  []frozenTree
	plain   []plainTree
	outside bool              // the workdir or project must not change, but isn't in Git
	trusted []*checkout       // whose filters Git may run, as they are before the call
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
	settings           []string          // files that Git config consists of, apart from the main one
	installed          map[item][]string // versions of new hooks that aren't a change
	frozen             map[item]string
	unfiltered         map[item]string   // files there whose filter is turned off
	plain              map[item]stamp    // files outside Git
	scopes             []scope           // where files are protected
	absent             map[string]string // submodules there that aren't checked out
	listed             []listed
	ignore             map[string]*ignoreRules // of frozen checkouts before the call, by their top
}

func newState() *state {
	return &state{control: newTree(), protected: newTree(), installed: map[item][]string{}, frozen: map[item]string{}, unfiltered: map[item]string{}, plain: map[item]stamp{}, ignore: map[string]*ignoreRules{}, absent: map[string]string{}}
}

// Take records everything that r forbids changing. In a run, ctx is the one that
// Trust.Begin returned.
func Take(ctx context.Context, r Rules) (*Snapshot, error) {
	p, err := r.plan(ctx)
	if err != nil {
		return nil, err
	}
	if ctx.Value(trustedKey{}) == nil {
		if ctx, err = trusting(ctx, p.trusted...); err != nil {
			return nil, err
		}
	}
	s := &Snapshot{plan: p, trusted: ctx.Value(trustedKey{}).(trusted), before: *newState(), lfs: writableByLFS(slices.Concat(p.repos, p.trusted))}
	if err = p.captureControl(ctx, &s.before); err != nil {
		return nil, err
	}
	if err = p.capture(ctx, &s.before); err != nil {
		return nil, err
	}
	return s, s.keep(ctx)
}

// keep records what the index and the next commit may have.
func (s *Snapshot) keep(ctx context.Context) error {
	leaveOut := func(repo *checkout) []string { return append(exclude(repo, s.plan.rules.State), otherCheckouts) }
	var scopes []scope
	for _, w := range s.plan.works {
		if specs := append(w.control, literal(w.repo, append(s.before.control.targets(), s.before.settings...))...); len(w.control) > 0 {
			scopes = append(scopes, scope{kind: ChangeControl, repo: w.repo, dir: w.dir, specs: append(specs, leaveOut(w.repo)...)})
		}
	}
	for _, p := range s.before.scopes {
		if p.onDisk {
			continue
		}
		p.specs = append(p.specs, literal(p.repo, s.before.protected.targets())...)
		scopes = append(scopes, p)
	}
	for _, sc := range scopes {
		k, err := sc.keep(ctx, nil)
		if err != nil {
			return err
		}
		k.lfs = s.lfs
		if sc.kind == ChangeProtected {
			if err := k.canCompare(ctx); err != nil {
				return err
			}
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
		k.lfs = s.lfs
		s.kept = append(s.kept, k)
	}
	return nil
}

// Changes compares the workspace with the snapshot. Each path is listed once.
// With an error there can be more changes than it returns.
func (s *Snapshot) Changes(ctx context.Context) ([]Change, error) {
	out, _, err := s.ChangesIn(ctx, nil)
	return out, err
}

// ChangesIn is Changes, and inside has the path of each changed file in dirs, the
// tops of worktrees that can be left behind. It is empty unless that is certainly
// all: everything could be compared, and nothing else changed.
func (s *Snapshot) ChangesIn(ctx context.Context, dirs []string) (out []Change, inside []string, err error) {
	ctx = context.WithValue(ctx, trustedKey{}, s.trusted)
	after := newState()
	after.ignore = s.before.ignore
	err = s.plan.captureControl(ctx, after)
	if err != nil {
		return nil, nil, err
	}
	control, err := s.before.controlChanges(after)
	control = slices.DeleteFunc(control, func(i item) bool { return s.fromLFS(i, after.control.files[i]) })
	found := map[string][]item{ChangeControl: control}
	errs := []error{err}
	// Git may not be able to look at the rest of what a call tampered with.
	if err := s.plan.capture(ctx, after); err != nil {
		errs = append(errs, err)
	} else {
		protected, protectedErr := s.before.protected.changes(after.protected)
		expected, expectedErr := s.expected(ctx, protected)
		if expectedErr != nil {
			protected = nil // some of them may be fine
		}
		errs = append(errs, protectedErr, expectedErr)
		found[ChangeProtected] = slices.DeleteFunc(protected, func(i item) bool { return expected[i] || s.fromLFS(i, after.protected.files[i]) })
		found[ChangeFrozen] = slices.DeleteFunc(differ(s.before.frozen, after.frozen), func(i item) bool {
			was, ok := s.before.unfiltered[i]
			return ok && after.unfiltered[i] == was || s.frozenFromLFS(i, after.frozen[i])
		})
		found[ChangeFrozen] = append(found[ChangeFrozen], plainChanges(s.before.plain, after.plain)...)
		for _, k := range s.kept {
			more, err := k.changed(ctx)
			errs = append(errs, err)
			found[k.kind] = append(found[k.kind], more...)
		}
	}
	if err = errors.Join(errs...); err == nil && s.Covers() {
		inside = within(dirs, slices.Concat(found[ChangeProtected], found[ChangeControl], found[ChangeFrozen]))
	}
	seen := map[string]bool{}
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
	return out, inside, err
}

// within returns the paths of items below the one of dirs that has them, or nil
// if one isn't in there. That must hold for the path before the call and for the
// real one now, since the call can put a link in place of a directory. A ref, HEAD
// or a setting is in the repository that all worktrees share, and a worktree's
// .git says which one that is.
func within(dirs []string, items []item) []string {
	var out []string
	for _, i := range items {
		name := ""
		for _, dir := range dirs {
			dir = realPath(dir)
			rel, err := filepath.Rel(dir, i.name)
			if i.root == "" && err == nil && filepath.IsLocal(rel) && rel != "." && rel != ".git" && below(dir, linkPath(i.name)) {
				name = rel
			}
		}
		if name == "" {
			return nil
		}
		out = append(out, name)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Covers reports whether Changes compares every directory that must not change.
// In a workdir or project outside Git, it notices only control files.
func (s *Snapshot) Covers() bool { return !s.plan.outside }

// controlChanges lists the control files that aren't as they were in s.
func (s *state) controlChanges(after *state) ([]item, error) {
	found, err := s.control.changes(after.control)
	return slices.DeleteFunc(found, func(i item) bool { return s.installs(i, after.control.files[i]) }), err
}

// installs reports a new hook that is the same in the checkout it came from.
// Tools such as Husky keep hooks in a directory that Git ignores, so a new
// worktree lacks them until the agent installs the dependencies.
func (s state) installs(i item, sum string) bool {
	_, old := s.control.files[i]
	return !old && slices.Contains(s.installed[i], sum)
}

// expected returns new files that match a protect pattern but come from
// setting up a checkout: ones that Git already ignored before the call, such
// as installed dependencies, and a submodule as it was recorded.
func (s *Snapshot) expected(ctx context.Context, changes []item) (map[item]bool, error) {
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
	return expected, nil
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
	p := plan{rules: r, home: r.Workdir, sources: map[string][]string{}, bases: map[string]string{}}
	project, err := findCheckout(ctx, r.Project)
	if err != nil {
		return p, err
	}
	if len(r.Control) > 0 {
		p.addControl(project, append(r.controlPaths(project, r.Project, project), r.Files...))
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
		p.trusted = append(p.trusted, repo)
		w := workTree{dir: dir, repo: repo}
		if repo != nil && slices.Contains(r.Write, dir) {
			if p.bases[repo.root], err = headCommit(ctx, repo.root); err != nil {
				return p, err
			}
		}
		if len(r.Control) > 0 {
			paths := r.controlPaths(project, dir, repo)
			p.addControl(repo, paths)
			if repo != nil {
				paths = append(paths, repo.hooks, repo.lfsConfig())
				p.sources[repo.hooks] = repo.hookSources(project)
			}
			w.control = literal(repo, paths)
			if repo != nil && repo.launched() != "" {
				w.control = append(w.control, strings.Replace(literal(repo, []string{repo.launched()})[0], "literal", "glob", 1)+"/*")
			}
		}
		p.works = append(p.works, w)
	}
	for _, f := range r.Frozen {
		f.Dir = realPath(f.Dir)
		repo, err := findCheckout(ctx, f.Dir)
		if err != nil {
			return p, err
		}
		switch {
		case repo != nil:
			p.trusted = append(p.trusted, repo)
			p.addFrozen(f, repo)
		case f.Whole: // only control files are compared
			p.outside = true
		default:
			t, repos, err := r.plain(ctx, f.Dir, p.works)
			if err != nil {
				return p, err
			}
			p.plain = append(p.plain, t)
			for _, repo := range repos {
				p.addFrozen(Frozen{Dir: repo.root, Refs: f.Refs}, repo)
			}
		}
	}
	return p, nil
}

func (p *plan) addFrozen(f Frozen, repo *checkout) {
	// Refs belong to the repository. In a worktree that Mola made, other
	// agents and the owner make branches that this one has no part in.
	r, work := p.rules, p.works[0].repo
	if below(r.State, f.Dir) || work != nil && work.common == repo.common && below(r.State, r.Workdir) {
		f.Refs = false
	}
	p.addControl(repo, nil)
	p.frozen = append(p.frozen, r.freeze(f, repo, p.bases))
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
		p.control = unique(append(append(p.control, filepath.Join(repo.common, "hooks"), repo.hooks, repo.lfsConfig()), repo.info()...))
		if !slices.ContainsFunc(p.repos, func(c *checkout) bool { return c.root == repo.root && c.prefix == repo.prefix }) {
			p.repos = append(p.repos, repo)
		}
	}
}

// hookSources are the directories where the same hooks are in the project's own
// checkout and in the main one of the repository. There are none for hooks
// outside the checkout, which all worktrees share.
func (c *checkout) hookSources(project *checkout) []string {
	rel, err := filepath.Rel(c.root, c.hooks)
	if err != nil || !filepath.IsLocal(rel) {
		return nil
	}
	var out []string
	if project != nil && project.common == c.common && project.root != c.root {
		out = append(out, filepath.Join(project.root, rel))
	}
	if main := filepath.Dir(c.common); filepath.Base(c.common) == ".git" && main != c.root {
		out = append(out, filepath.Join(main, rel))
	}
	return unique(out)
}

// captureControl adds the control files to s.
func (p plan) captureControl(ctx context.Context, s *state) error {
	for _, path := range p.control {
		if err := s.control.add(path); err != nil {
			return err
		}
	}
	for _, repo := range p.repos {
		launched, _ := os.ReadDir(repo.launched()) // nothing if there is no such directory
		for _, e := range launched {
			if e.IsDir() {
				continue
			}
			if err := s.control.add(filepath.Join(repo.launched(), e.Name())); err != nil {
				return err
			}
		}
		if err := s.addRepository(ctx, repo); err != nil {
			return err
		}
	}
	for hooks, sources := range p.sources {
		for _, dir := range sources {
			if err := s.addInstalled(hooks, dir); err != nil {
				return err
			}
		}
	}
	return nil
}

// addRepository records which repository Git takes repo's directory for now, and
// its config. A .git or commondir file can lead Git to other config and hooks
// while those that it used before stay as they are.
func (s *state) addRepository(ctx context.Context, repo *checkout) error {
	dir := filepath.Join(repo.root, repo.prefix)
	if _, err := os.Stat(dir); missing(err) {
		dir = repo.root // the agent may delete the directory it was in
	}
	if _, err := os.Stat(dir); missing(err) {
		return nil
	}
	now, err := findCheckout(ctx, dir)
	if errors.Is(err, errUnclear) || err == nil && now == nil {
		return nil // what was recorded for it is missing then, which is a change
	}
	if err != nil {
		return err
	}
	git := filepath.Join(now.root, ".git")
	sum, err := fingerprint(git)
	if err != nil {
		return err
	}
	s.control.set(git, strings.Join([]string{sum, now.root, now.common, now.gitDir, now.format}, "\n"))
	config, err := now.config(ctx)
	if err != nil {
		return err
	}
	s.control.set(filepath.Join(now.common, "config"), config.sum)
	s.control.setItem(item{repo.root, hooksPath}, now.hooks) // which an include can change
	s.settings = append(s.settings, config.files...)
	for _, path := range append(config.files, filepath.Join(now.gitDir, "commondir"), filepath.Join(now.common, "commondir")) {
		if err := s.control.add(path); err != nil {
			return err
		}
	}
	return nil
}

// capture adds the rest to s.
func (p plan) capture(ctx context.Context, s *state) error {
	for _, w := range p.works {
		if len(p.rules.Protect) == 0 {
			break
		}
		scopes, absent, err := p.rules.protected(ctx, scope{repo: w.repo, dir: w.dir}, p.rules.Protect)
		if err != nil {
			return err
		}
		s.scopes = append(s.scopes, scopes...)
		maps.Copy(s.absent, absent)
	}
	for _, sc := range s.scopes {
		if err := sc.read(ctx, s.protected); err != nil {
			return err
		}
	}
	for _, t := range p.frozen {
		touched, err := t.add(ctx, p.bases, s)
		if err != nil {
			return err
		}
		s.listed = append(s.listed, touched...)
	}
	for _, t := range p.plain {
		if err := t.add(s.plain); err != nil {
			return err
		}
	}
	return nil
}

func (s state) addInstalled(hooks, source string) error {
	return eachFile(source, func(path string) error {
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		sum, err := fingerprint(path)
		i := item{"", filepath.Join(hooks, rel)}
		s.installed[i] = append(s.installed[i], sum)
		return err
	})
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
	if strings.HasPrefix(i.name, "refs/") || i.name == "HEAD" || i.name == hooksPath {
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

// hooksPath is what a report calls the directory of the hooks.
const hooksPath = "core.hooksPath"

// launched is the directory of the hooks that those in c.hooks only start, or "".
// That is how Husky does it: .husky/_/pre-commit runs .husky/pre-commit.
func (c *checkout) launched() string {
	dir := filepath.Dir(c.hooks)
	if filepath.Base(c.hooks) != "_" || dir == c.root || !below(c.root, dir) {
		return ""
	}
	return dir
}

// lfsConfig is a tracked file that can tell Git LFS which server to ask.
func (c *checkout) lfsConfig() string { return filepath.Join(c.root, ".lfsconfig") }

func (c *checkout) file(name string) item { return item{"", filepath.Join(c.root, name)} }

// errUnclear is what findCheckout returns if Git can't make out a repository.
var errUnclear = errors.New("git can't describe")

// findCheckout returns nil if dir isn't in a Git working tree.
func findCheckout(ctx context.Context, dir string) (*checkout, error) {
	out, message, err := tryGit(ctx, dir, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir", "--git-dir", "--git-path", "hooks", "--show-object-format")
	if err != nil || strings.Contains(message, "not a git repository") {
		return nil, err
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if message != "" || len(lines) != 5 {
		return nil, fmt.Errorf("%w %s: %s%s", errUnclear, dir, message, out)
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

// Root returns the top of the Git working tree that holds dir, or "" outside
// Git. Unlike Top it asks Git, so a stray .git can't end the tree early.
func Root(ctx context.Context, dir string) (string, error) {
	c, err := findCheckout(ctx, dir)
	if c == nil {
		return "", err
	}
	return c.root, err
}

// Head returns the last commit of the checkout that holds dir, or "" if there is
// none.
func Head(ctx context.Context, dir string) (string, error) { return headCommit(ctx, dir) }

func headCommit(ctx context.Context, dir string) (string, error) {
	commit, _, err := tryGit(ctx, dir, "rev-parse", "-q", "--verify", "HEAD^{commit}")
	return strings.TrimSpace(commit), err // empty before the first commit
}

// config is what Git config says in a checkout.
type config struct {
	sum     string   // of the repository's own
	files   []string // that belong to it, apart from the main one
	message string   // of Git, if it can't read it
	// What is in effect here, all that the repository itself has, also if it isn't,
	// and what the owner set up for every repository.
	here, own, outside filters
}

// config reads Git's config. The repository's own includes a file that only this
// worktree has, and all that it can include, also if a condition isn't met here
// and now. The sum leaves out what Git and Worktrunk record about each branch, and
// Git LFS about its work: creating or pushing one is not a change of
// configuration. The owner's config outside the repository counts only for files
// that it includes from in here, or from another repository of the run. So does
// one that it reaches through a link in there.
func (c *checkout) config(ctx context.Context) (out config, err error) {
	main := filepath.Join(c.common, "config")
	out = config{files: []string{filepath.Join(c.gitDir, "config.worktree")}, here: filters{}, own: filters{}, outside: filters{}}
	list, message, err := tryGit(ctx, c.root, "config", "--list", "--includes", "--show-scope", "--show-origin", "-z")
	if err != nil {
		return out, err
	}
	if out.message = message; message != "" { // so compare it as it is
		out.sum, err = fingerprint(main)
		return out, err
	}
	var kept, named []string
	t, _ := ctx.Value(trustedKey{}).(trusted)
	known := map[string]bool{}
	inRepository := func(path string) bool {
		in, ok := known[path]
		if !ok {
			in = slices.ContainsFunc(places(path), func(p string) bool { p = trueCase(p); return c.holds(p) || t.hold(p) })
			known[path] = in
		}
		return in
	}
	include := func(from, entry string, mine bool) {
		if path := includes(from, entry); path != "" && (mine || inRepository(path)) && !slices.Contains(named, path) {
			named = append(named, path)
		}
	}
	paths, inside := map[string]string{}, map[string]bool{} // by what Git calls the file
	fields := strings.Split(list, "\x00")                   // scope, origin, and the key and value
	for i := 0; i+2 < len(fields); i += 3 {
		scope, origin, entry := fields[i], fields[i+1], fields[i+2]
		out.here.add(entry)
		name, isFile := strings.CutPrefix(origin, "file:")
		if !isFile {
			out.outside.add(entry)
			continue
		}
		path := paths[origin]
		if path == "" {
			if path = name; !filepath.IsAbs(path) {
				path = filepath.Join(c.root, path)
			}
			inside[origin] = inRepository(path)
			path = linkPath(path)
			paths[origin] = path
		}
		mine := scope == "local" || scope == "worktree" || inside[origin]
		include(path, entry, mine)
		if !mine {
			out.outside.add(entry)
			continue
		}
		out.own.add(entry)
		if path != main {
			out.files = append(out.files, path)
		} else if !recorded(entry) {
			kept = append(kept, entry)
		}
	}
	read := slices.Collect(maps.Values(paths))
	for i := 0; i < len(named); i++ { // which grows
		if info, err := os.Stat(named[i]); err != nil || !info.Mode().IsRegular() || slices.Contains(read, named[i]) {
			continue
		}
		list, _, err := tryGit(ctx, c.root, "config", "--file", named[i], "--list", "-z") // nothing if it isn't config
		if err != nil {
			return out, err
		}
		for entry := range strings.SplitSeq(list, "\x00") {
			include(named[i], entry, true)
			out.own.add(entry)
		}
	}
	out.sum, out.files = hash([]byte(strings.Join(kept, "\x00"))), unique(append(out.files, named...))
	return out, nil
}

// holds reports whether path is in the checkout, in the main one of its
// repository, or in the Git directory.
func (c *checkout) holds(path string) bool {
	return below(c.root, path) || below(c.common, path) || filepath.Base(c.common) == ".git" && below(filepath.Dir(c.common), path)
}

// recorded reports config that Git, Worktrunk and Git LFS write as they work.
func recorded(entry string) bool {
	key, _, _ := strings.Cut(entry, "\n")
	return strings.HasPrefix(key, "branch.") || strings.HasPrefix(key, "worktrunk.") ||
		key == "lfs.repositoryformatversion" || strings.HasPrefix(key, "lfs.") && (strings.HasSuffix(key, ".access") || strings.HasSuffix(key, ".locksverify"))
}

// includes returns the file that an entry of the config file from includes, if
// that is what it does.
func includes(from, entry string) string {
	key, path, _ := strings.Cut(entry, "\n")
	if key != "include.path" && !(strings.HasPrefix(key, "includeif.") && strings.HasSuffix(key, ".path")) || path == "" {
		return ""
	}
	if rest, ok := strings.CutPrefix(path, "~"); ok {
		name, rest, _ := strings.Cut(rest, "/")
		home, _ := os.UserHomeDir()
		if u, err := user.Lookup(name); err == nil {
			home = u.HomeDir
		}
		path = filepath.Join(home, rest)
	} else if !filepath.IsAbs(path) {
		path = filepath.Join(filepath.Dir(from), path)
	}
	return linkPath(path)
}

// linkPath is the real path of a file that can itself be a link.
func linkPath(path string) string {
	return filepath.Join(realPath(filepath.Dir(path)), filepath.Base(path))
}

// places returns where path leads: each link on the way, and the end.
func places(path string) (out []string) {
	at, rest := "/", strings.Split(path, "/")
	for len(rest) > 0 && len(out) < 100 { // links can go round in circles
		next := filepath.Join(at, rest[0])
		rest = rest[1:]
		target, err := os.Readlink(next)
		if err != nil {
			at = next
			continue
		}
		out = append(out, next)
		if filepath.IsAbs(target) {
			at = "/"
		}
		rest = append(strings.Split(target, "/"), rest...)
	}
	return append(out, at)
}

// tryGit runs Git and returns its output or, if it failed, its message.
func tryGit(ctx context.Context, dir string, args ...string) (out, message string, err error) {
	return runGit(ctx, dir, "", args...)
}

// runGit is tryGit with something to read on stdin. A command that reads files
// on disk can run filters: see filtered.
func runGit(ctx context.Context, dir, stdin string, args ...string) (out, message string, err error) {
	return runGitWith(ctx, dir, stdin, nil, args...)
}

func runGitWith(ctx context.Context, dir, stdin string, env []string, args ...string) (out, message string, err error) {
	c := reading(dir, env, args...)
	c.Stdin = strings.NewReader(stdin)
	r, err := proc.Run(ctx, c)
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

// reading is a Git command that only looks at a repository. An agent may have
// changed the repository, and Git would run what its config and hooks name, so
// it starts no file monitor or hook, and leaves the index alone. It fetches
// nothing that a partial clone lacks: whatever is checked out is there. Git
// before 2.45 knows only the second way to say so. It also doesn't show one
// commit in place of another, and gets none of the credentials that Mola was
// started with. For a submodule, git diff could start another git diff there.
func reading(dir string, env []string, args ...string) proc.Cmd {
	config := []string{"core.fsmonitor=false", "diff.autoRefreshIndex=false", "diff.submodule=short"}
	if args[0] != "rev-parse" { // which runs none, and says where they are
		config = append(config, "core.hooksPath=/dev/null")
	}
	all := []string{"--no-optional-locks", "--no-replace-objects"}
	for _, c := range config {
		all = append(all, "-c", c)
	}
	env = append(env, "LC_ALL=C", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")
	return proc.Cmd{Name: Git, Args: append(all, args...), Dir: dir, Env: env, Unset: secret.Names(os.Environ()), Timeout: 2 * time.Minute}
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	out, message, err := tryGit(ctx, dir, args...)
	return finished(dir, args, out, message, err)
}

// finished makes an error of Git's message.
func finished(dir string, args []string, out, message string, err error) (string, error) {
	if err == nil && message != "" {
		i := slices.IndexFunc(args, func(a string) bool { return !strings.HasPrefix(a, "-") })
		err = fmt.Errorf("git %s in %s: %s", args[max(i, 0)], dir, message)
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

// What exclude returns starts with one of these. See splitExcluded.
const (
	excludeAll = ":(top,exclude)"
	excludeDir = ":(top,exclude,literal)"
)

// exclude is a pathspec that leaves dir out, if it is in repo.
func exclude(repo *checkout, dir string) []string {
	rel, err := filepath.Rel(repo.root, dir)
	switch {
	case err != nil || !filepath.IsLocal(rel):
		return nil
	case rel == ".":
		return []string{excludeAll}
	}
	return []string{excludeDir + filepath.ToSlash(rel)}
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
