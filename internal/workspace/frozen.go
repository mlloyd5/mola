package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// frozenTree is a checkout in which nothing may change, or a directory in it.
type frozenTree struct {
	repo *checkout
	only string   // the directory to compare, or empty for the whole checkout
	skip []string // directories that aren't compared
	refs bool     // compare branches and tags too
	// The agent may commit here, so files are compared with this commit, the
	// one before the call, and not with the last one.
	commits bool
	base    string
}

// listed are the files that a frozenTree recorded in a checkout where the
// agent may commit.
type listed struct {
	repo  *checkout
	specs []string
	names []string
}

func (r Rules) freeze(f Frozen, repo *checkout, bases map[string]string) frozenTree {
	t := frozenTree{repo: repo, skip: []string{r.State}, refs: f.Refs}
	dir := repo.root
	if !f.Whole {
		dir = realPath(f.Dir)
		t.only = dir
	}
	for _, w := range r.Write {
		// Around a frozen directory, a writable one doesn't thaw it.
		if Within(dir, w) {
			t.skip = append(t.skip, w)
		}
	}
	return t.in(repo, bases)
}

// in is t for one checkout, its own or one inside it.
func (t frozenTree) in(repo *checkout, bases map[string]string) frozenTree {
	t.repo = repo
	t.base, t.commits = bases[repo.root]
	return t
}

func (t frozenTree) specs() []string {
	specs := []string{":(top)"}
	if t.only != "" {
		specs = literal(t.repo, []string{t.only})
	}
	for _, dir := range t.skip {
		specs = append(specs, exclude(t.repo, dir)...)
	}
	return append(specs, otherCheckouts)
}

// list returns the tracked files of t and the untracked ones that Git doesn't
// ignore. After the call it goes by the rules from before it: a new directory can
// bring a .gitignore that hides all of it.
func (t frozenTree) list(ctx context.Context, s *state) ([]entry, error) {
	// Another part of the checkout can be frozen too, without the same exceptions.
	// The first is the state directory.
	now, err := readIgnoreRules(ctx, t.repo, append(exclude(t.repo, t.skip[0]), otherCheckouts))
	if err != nil {
		return nil, err
	}
	before := s.ignore[t.repo.root]
	if before == nil { // it is before the call, or the call made this repository
		s.ignore[t.repo.root] = now
	}
	if before == nil || before.same(now) {
		return lsFiles(ctx, t.repo.root, []string{"--others", "--exclude-standard"}, t.specs())
	}
	entries, err := lsFiles(ctx, t.repo.root, []string{"--others"}, t.specs())
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.untracked() {
			names = append(names, e.name)
		}
	}
	ignored, err := before.ignored(ctx, names)
	return slices.DeleteFunc(entries, func(e entry) bool { return e.untracked() && ignored[e.name] }), err
}

// add records what is not as it was committed, with the content of each file.
// Files that Git ignores are not compared.
func (t frozenTree) add(ctx context.Context, bases map[string]string, s *state) ([]listed, error) {
	out := s.frozen
	entries, err := t.list(ctx, s)
	if err != nil {
		return nil, err
	}
	var touched []listed
	if t.commits {
		names, err := t.addSince(ctx, entries, out)
		if err != nil {
			return nil, err
		}
		touched = append(touched, listed{t.repo, t.specs(), names})
	} else if err := t.addStatus(ctx, entries, out); err != nil {
		return nil, err
	}
	unfiltered, err := t.repo.unfiltered(ctx, entries)
	if err != nil {
		return nil, err
	}
	for _, e := range unfiltered {
		sum, err := fingerprint(filepath.Join(t.repo.root, e.name))
		if err != nil {
			return nil, err
		}
		s.unfiltered[t.repo.file(e.name)] = fmt.Sprintf("%c %s %s %s", e.tag, e.mode, e.id, sum)
	}
	inner, err := t.repo.inner(ctx, entries)
	if err != nil {
		return nil, err
	}
	for _, i := range inner {
		if i.repo == nil || slices.ContainsFunc(t.skip, func(dir string) bool { return below(dir, i.path) }) {
			continue
		}
		sub := t.in(i.repo, bases)
		sub.only = ""
		if err := sub.addSettings(ctx, out); err != nil {
			return nil, err
		}
		more, err := sub.add(ctx, bases, s)
		if err != nil {
			return nil, err
		}
		touched = append(touched, more...)
	}
	return touched, nil
}

// addSettings records what else in the repository could hide a change. For the
// outer checkout these are control files.
func (t frozenTree) addSettings(ctx context.Context, out map[item]string) error {
	config, err := t.repo.config(ctx)
	if err != nil {
		return err
	}
	out[item{"", filepath.Join(t.repo.common, "config")}] = config.sum
	for _, path := range append(t.repo.info(), config.files...) {
		sum, err := fingerprint(realPath(path))
		if err != nil {
			return err
		}
		out[item{"", path}] = sum
	}
	return nil
}

// addStatus records the state of every file that isn't as the last commit has
// it, and the commit, branch and refs themselves.
func (t frozenTree) addStatus(ctx context.Context, entries []entry, out map[item]string) error {
	root := t.repo.root
	// The listing has the untracked files, so status needn't look for them.
	// Nor in submodules, which add visits, with only the filters they may run.
	args := append([]string{"status", "--porcelain=v2", "-z", "--no-renames", "--untracked-files=no", "--ignore-submodules=dirty", "--"}, t.specs()...)
	status, err := t.repo.gitFiltered(ctx, root, args...)
	if err != nil {
		return err
	}
	state := map[string]string{}
	for line := range strings.SplitSeq(status, "\x00") {
		// "1 XY sub mH mI mW hH hI name", or for a conflict, which has more
		// versions, "u XY sub m1 m2 m3 mW h1 h2 h3 name".
		fields := 9
		if strings.HasPrefix(line, "u ") {
			fields = 11
		}
		f := strings.SplitN(line, " ", fields)
		if len(f) < fields {
			continue
		}
		name := f[fields-1]
		if f[2][0] == 'S' && t.skipsIn(name) { // the agent may change files in there
			state[name] = f[1][:1] + f[fields-2]
			continue
		}
		state[name] = strings.Join(f[:fields-1], " ")
	}
	for _, e := range entries {
		if e.untracked() || e.hidden() {
			state[e.name] += string(e.tag)
		}
	}
	for name, s := range state {
		sum, err := fingerprint(filepath.Join(root, name))
		if err != nil {
			return err
		}
		out[t.repo.file(name)] = s + " " + sum
	}
	return t.addHead(ctx, out)
}

func (t frozenTree) addHead(ctx context.Context, out map[item]string) error {
	root := t.repo.root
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
	if !t.refs {
		return nil
	}
	refs, err := git(ctx, root, "for-each-ref", "--format=%(refname) %(objectname)")
	if err != nil {
		return err
	}
	for line := range strings.Lines(refs) {
		if name, id, _ := strings.Cut(strings.TrimSpace(line), " "); !sharedRef(name) {
			out[item{root, name}] = id
		}
	}
	return nil
}

// addSince records what each file holds that differs from the commit before
// the call, and returns their names. Committing a file as it is changes
// nothing here.
func (t frozenTree) addSince(ctx context.Context, entries []entry, out map[item]string) ([]string, error) {
	base, err := t.repo.tree(ctx, t.base)
	if err != nil {
		return nil, err
	}
	blobs, err := t.repo.diff(ctx, t.repo.root, t.specs(), "diff", base)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, b := range blobs {
		names = append(names, b.name)
	}
	for _, e := range entries {
		if e.untracked() || e.hidden() {
			names = append(names, e.name)
		}
	}
	names = unique(names)
	names = slices.DeleteFunc(names, t.skipsIn)
	for _, name := range names {
		sum, err := fingerprint(filepath.Join(t.repo.root, name))
		if err != nil {
			return nil, err
		}
		out[t.repo.file(name)] = sum
	}
	return names, nil
}

// skipsIn reports whether name is a directory with a part that isn't compared.
func (t frozenTree) skipsIn(name string) bool {
	return slices.ContainsFunc(t.skip, func(dir string) bool { return below(filepath.Join(t.repo.root, name), dir) })
}

// sharedRef reports refs that change without anyone touching this checkout:
// Mola's own branches in other runs, what an editor fetches, and the stash,
// which all worktrees of a repository share.
func sharedRef(name string) bool {
	return name == "refs/stash" || strings.HasPrefix(name, "refs/heads/mola/") || strings.HasPrefix(name, "refs/remotes/") || strings.HasPrefix(name, "refs/prefetch/")
}

// entry is a line of git ls-files: a tracked file, or an untracked one.
type entry struct {
	tag            byte
	mode, id, name string // the first two are empty for an untracked file
}

const submoduleMode = "160000"

func (e entry) untracked() bool { return e.tag == '?' }

// hidden reports a file that Git was told to take as unchanged, so that its
// status says nothing.
func (e entry) hidden() bool { return e.tag == 'S' || e.tag >= 'a' && e.tag <= 'z' }

// inner reports a submodule or a directory that is a repository of its own.
func (e entry) inner() bool {
	return e.mode == submoduleMode || e.untracked() && strings.HasSuffix(e.name, "/")
}

// lsFiles lists tracked files, and untracked ones if others says so. Names are
// relative to the top of the checkout. A file in conflict has no ID. Git itself
// would list a name that leads out of the checkout, which only a tampered index
// has. Git never sees what specs exclude: if all others share a directory,
// git ls-files compares only the rest of each path, also with an excluded one, and
// then lists too little or too much. Other commands don't.
func lsFiles(ctx context.Context, dir string, others, specs []string) ([]entry, error) {
	specs, excluded := splitExcluded(specs)
	args := append([]string{"ls-files", "-z", "-v", "-s", "--full-name", "--cached"}, others...)
	out, err := git(ctx, dir, append(append(args, "--"), specs...)...)
	if err != nil {
		return nil, err
	}
	var entries []entry
	for line := range strings.SplitSeq(out, "\x00") {
		if len(line) < 3 {
			continue
		}
		e := entry{tag: line[0], name: line[2:]}
		if !e.untracked() {
			info, name, _ := strings.Cut(e.name, "\t")
			f := strings.Fields(info) // mode, ID and stage
			if len(f) != 3 {
				continue
			}
			e.name, e.mode = name, f[0]
			if f[2] == "0" {
				e.id = f[1]
			}
		}
		if !filepath.IsLocal(e.name) {
			return nil, fmt.Errorf("the index of %s has the invalid path %q", dir, e.name)
		}
		if !excluded(e.name) {
			entries = append(entries, e)
		}
	}
	return entries, nil
}

// splitExcluded takes otherCheckouts and what exclude returns out of specs, and
// returns a function that says whether they cover a path.
func splitExcluded(specs []string) (rest []string, excluded func(name string) bool) {
	var dirs []string
	all, others := false, false
	for _, spec := range specs {
		if dir, ok := strings.CutPrefix(spec, excludeDir); ok {
			dirs = append(dirs, dir+"/")
		} else if spec == excludeAll {
			all = true
		} else if spec == otherCheckouts {
			others = true
		} else {
			rest = append(rest, spec)
		}
	}
	return rest, func(name string) bool {
		return all || others && strings.Contains("/"+name, "/.claude/worktrees/") ||
			slices.ContainsFunc(dirs, func(dir string) bool { return strings.HasPrefix(name+"/", dir) })
	}
}

// inner is a repository inside a checkout: a submodule, or one that the outer
// repository sees as a single untracked directory.
type inner struct {
	path string
	id   string    // the commit the outer index has for a submodule
	repo *checkout // nil for a submodule that isn't checked out
	// It isn't a submodule, or not yet.
	untracked bool
}

// inner finds the repositories among entries. It leaves out other worktrees of
// the same repository, where someone else may be working.
func (c *checkout) inner(ctx context.Context, entries []entry) ([]inner, error) {
	var out []inner
	for _, e := range entries {
		if !e.inner() {
			continue
		}
		i := inner{path: filepath.Join(c.root, e.name), id: e.id, untracked: e.untracked()}
		repo, err := checkoutAt(ctx, i.path)
		if err != nil {
			return nil, err
		}
		if repo != nil && repo.common == c.common || repo == nil && e.untracked() {
			continue
		}
		i.repo = repo
		out = append(out, i)
	}
	return out, nil
}

// checkoutAt returns the checkout whose top is path, or nil. It fails if there
// is a .git that makes Git work somewhere else, since the files at path would
// then go unseen.
func checkoutAt(ctx context.Context, path string) (*checkout, error) {
	if _, err := os.Lstat(filepath.Join(path, ".git")); err != nil {
		return nil, nil
	}
	repo, err := findCheckout(ctx, path)
	if err != nil || repo == nil {
		return nil, err
	}
	if repo.prefix != "." {
		return nil, fmt.Errorf("%s has a .git, but Git takes it for a part of the checkout at %s", path, repo.root)
	}
	return repo, nil
}
