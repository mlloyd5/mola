package workspace

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// scope is a part of a checkout, as pathspecs that Git reads in dir.
type scope struct {
	kind  string // of a change here
	repo  *checkout
	dir   string
	specs []string
	outer *checkout // the checkout that this one is inside, if any
	// The outer checkout ignores this one. Its index and commits don't ship
	// with anything, and there can be dozens, so only its files are compared.
	onDisk bool
}

// kept is what the files of a scope held before the call, by the IDs under
// which Git stores them. The files on disk don't tell everything: an agent can
// stage or commit a change and then put the file back, and the change ships
// with the next commit or push.
type kept struct {
	scope
	head     string
	recorded []string          // the commits that the outer checkout had for this one
	staged   map[string]string // in the index
	held     map[string]string // on disk
	// The modes that go with these IDs. An executable file, a link and a plain
	// file can have the same one.
	stagedMode, heldMode map[string]string
	noExec               bool               // Git doesn't go by the disk for what is executable
	complete             bool               // held has every file there was
	ignore               *ignoreRules       // for a protected scope
	lfs                  map[item]lfsWrites // as in Snapshot
}

// keep records a scope. For a frozen one, names are the files that weren't as
// committed. For others it reads every file from disk that Git doesn't ignore.
func (s scope) keep(ctx context.Context, names []string) (kept, error) {
	k := kept{scope: s, staged: map[string]string{}, stagedMode: map[string]string{}, heldMode: map[string]string{}, complete: s.kind != ChangeFrozen}
	var err error
	if k.head, err = headCommit(ctx, s.repo.root); err != nil {
		return k, err
	}
	if k.recorded, err = s.recordedCommits(ctx); err != nil {
		return k, err
	}
	entries, err := lsFiles(ctx, s.dir, []string{"--others", "--exclude-standard"}, s.specs)
	if err != nil {
		return k, err
	}
	for _, e := range entries {
		if !e.untracked() {
			k.staged[e.name], k.stagedMode[e.name] = e.id, e.mode
		}
		if k.complete {
			names = append(names, e.name)
		}
	}
	if k.held, err = s.repo.blobIDs(ctx, names, k.staged); err != nil {
		return k, err
	}
	exec, _, err := tryGit(ctx, s.repo.root, "config", "--type=bool", "core.fileMode")
	if err != nil {
		return k, err
	}
	k.noExec = exec == "false\n"
	for name := range k.held {
		if info, err := os.Lstat(filepath.Join(s.repo.root, name)); err == nil {
			k.heldMode[name] = k.gitMode(name, info.Mode())
		}
	}
	return k, nil
}

// gitMode returns the mode that Git gives a file when it stages it.
func (k kept) gitMode(name string, mode fs.FileMode) string {
	staged := k.stagedMode[name]
	switch {
	case mode.IsDir():
		return submoduleMode
	case mode&fs.ModeSymlink != 0:
		return "120000"
	case k.noExec && strings.HasPrefix(staged, "100"):
		return staged
	case mode&0o100 != 0 && !k.noExec:
		return "100755"
	}
	return "100644"
}

// canCompare returns an error if a file that isn't as it was staged needs a
// filter that is turned off. Mola can't tell which ID it gets once the agent
// stages it, and that alone is no change.
func (k kept) canCompare(ctx context.Context) error {
	if _, off, err := k.repo.overrides(ctx, "clean"); err != nil || len(off) == 0 {
		return err
	}
	changed, err := k.repo.diff(ctx, k.dir, k.specs, "diff")
	if err != nil {
		return err
	}
	var names []string
	for name, id := range k.held {
		_, tracked := k.staged[name]
		if id != "" && (!tracked || slices.ContainsFunc(changed, func(b blob) bool { return b.name == name })) {
			names = append(names, name)
		}
	}
	return k.repo.needs(ctx, "clean", names)
}

// had reports whether a version of a file was there before the call, on disk
// or in the index, or is a hook that Git LFS wrote. An empty ID stands for no
// file.
func (k kept) had(b blob) bool {
	if held, ok := k.held[b.name]; (ok || k.complete) && held == b.id && (b.id == "" || k.heldMode[b.name] == b.mode) {
		return true
	}
	if k.staged[b.name] == b.id && (b.id == "" || k.stagedMode[b.name] == b.mode) {
		return true
	}
	w := k.lfs[k.repo.file(b.name)]
	mode := fs.FileMode(0o644)
	if w.exec {
		mode = 0o755
	}
	return k.gitMode(b.name, mode) == b.mode && slices.ContainsFunc(w.texts, func(text string) bool { return k.repo.blobID([]byte(text)) == b.id })
}

// changed lists the files of which another version was staged or committed.
func (k kept) changed(ctx context.Context) ([]item, error) {
	if k.outer != nil {
		if there, err := k.inPlace(ctx); err != nil {
			return nil, err
		} else if !there {
			return k.changedWithout(ctx)
		}
	}
	old, err := k.repo.tree(ctx, k.head)
	if err != nil {
		return nil, err
	}
	diffs := [][]string{{"diff-index", "--cached", old}}
	now, err := headCommit(ctx, k.repo.root)
	if err != nil {
		return nil, err
	}
	commits, err := k.recordedCommits(ctx)
	if err != nil {
		return nil, err
	}
	var out []item
	for _, id := range unique(append(commits, now)) {
		if id == "" || id == k.head || slices.Contains(k.recorded, id) {
			continue
		}
		if _, message, err := tryGit(ctx, k.repo.root, "rev-parse", "-q", "--verify", id+"^{commit}"); err != nil {
			return nil, err
		} else if message != "" { // it can't be compared, so name the submodule
			out = append(out, item{"", k.repo.root})
			continue
		}
		diffs = append(diffs, []string{"diff-tree", "-r", old, id})
	}
	for _, args := range diffs {
		blobs, err := k.repo.diff(ctx, k.dir, k.specs, args...)
		if err != nil {
			return nil, err
		}
		for _, b := range blobs {
			if !k.had(b) {
				out = append(out, k.repo.file(b.name))
			}
		}
	}
	return out, nil
}

// inPlace reports whether an inner repository is still where it was, with the
// commit it had. An agent may delete a dependency or clone it again.
func (k kept) inPlace(ctx context.Context) (bool, error) {
	repo, err := checkoutAt(ctx, k.repo.root)
	if err != nil || repo == nil || repo.common != k.repo.common {
		return false, err
	}
	if k.head == "" {
		return true, nil
	}
	_, message, err := tryGit(ctx, repo.root, "rev-parse", "-q", "--verify", k.head+"^{commit}")
	return message == "", err
}

// changedWithout is changed for an inner repository that is gone. Comparing the
// files on disk shows which of them went with it. What remains is a new commit
// for it in the outer checkout, which can't be compared, so it names the
// submodule.
func (k kept) changedWithout(ctx context.Context) ([]item, error) {
	commits, err := k.recordedCommits(ctx)
	if err != nil {
		return nil, err
	}
	for _, id := range commits {
		if id != "" && id != k.head && !slices.Contains(k.recorded, id) {
			return []item{{"", k.repo.root}}, nil
		}
	}
	return nil, nil
}

// recordedCommits returns the commits that the outer checkout has for this
// one, in its index and its last commit.
func (s scope) recordedCommits(ctx context.Context) ([]string, error) {
	if s.outer == nil {
		return nil, nil
	}
	// Without its .git, Git would answer for a repository further out.
	if _, err := os.Lstat(filepath.Join(s.outer.root, ".git")); err != nil {
		return nil, nil
	}
	name, err := filepath.Rel(s.outer.root, s.repo.root)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, where := range []string{":", "HEAD:"} {
		id, _, err := tryGit(ctx, s.outer.root, "rev-parse", "-q", "--verify", where+filepath.ToSlash(name))
		if err != nil {
			return nil, err
		}
		if id = strings.TrimSpace(id); id == "" {
			continue
		}
		// The outer repository doesn't have a submodule's commit. It does have
		// the tree or file that has taken the submodule's place.
		kind, _, err := tryGit(ctx, s.outer.root, "cat-file", "-t", id)
		if err != nil {
			return nil, err
		}
		if kind = strings.TrimSpace(kind); kind != "tree" && kind != "blob" {
			out = append(out, id)
		}
	}
	return out, nil
}

// protected returns the scopes that patterns cover in s: one in its own
// checkout, and one in each repository inside. absent has the submodules that
// aren't checked out, with the commit recorded for each.
func (r Rules) protected(ctx context.Context, s scope, patterns []string) (scopes []scope, absent map[string]string, err error) {
	s.kind = ChangeProtected
	patterns = withContents(patterns)
	for _, p := range patterns {
		s.specs = append(s.specs, ":(glob)"+p)
	}
	leaveOut := append(exclude(s.repo, r.State), otherCheckouts)
	s.specs = append(s.specs, leaveOut...)
	scopes, absent = []scope{s}, map[string]string{}
	entries, err := lsFiles(ctx, s.dir, []string{"--others"}, append([]string{"."}, leaveOut...))
	if err != nil {
		return nil, nil, err
	}
	rest := map[string][]string{} // by path, the patterns that can match in there
	for _, e := range entries {
		path := filepath.Join(s.repo.root, e.name)
		if rel, err := filepath.Rel(s.dir, path); err == nil && e.inner() {
			rest[path] = patternsBelow(patterns, filepath.ToSlash(rel))
		}
	}
	entries = slices.DeleteFunc(entries, func(e entry) bool { return len(rest[filepath.Join(s.repo.root, e.name)]) == 0 })
	inners, err := s.repo.inner(ctx, entries)
	if err != nil {
		return nil, nil, err
	}
	ignored, err := s.repo.ignoredInner(ctx, inners)
	if err != nil {
		return nil, nil, err
	}
	for _, i := range inners {
		if i.repo == nil {
			absent[i.path] = i.id
			continue
		}
		in := scope{repo: i.repo, dir: i.path, outer: s.repo, onDisk: s.onDisk || ignored[i.path]}
		more, moreAbsent, err := r.protected(ctx, in, rest[i.path])
		if err != nil {
			return nil, nil, err
		}
		scopes = append(scopes, more...)
		maps.Copy(absent, moreAbsent)
	}
	return scopes, absent, nil
}

// ignoredInner returns the paths of those inner repositories that c ignores.
func (c *checkout) ignoredInner(ctx context.Context, inners []inner) (map[string]bool, error) {
	paths := map[string]string{}
	for _, i := range inners {
		if rel, err := filepath.Rel(c.root, i.path); err == nil && i.untracked {
			paths[filepath.ToSlash(rel)] = i.path
		}
	}
	ignored, err := checkIgnore(ctx, c.root, slices.Collect(maps.Keys(paths)))
	out := map[string]bool{}
	for name := range ignored {
		out[paths[name]] = true
	}
	return out, err
}

// withContents adds what is in the directories that a pattern matches. Git does
// that itself only for a pattern without wildcards. A "*" at the end stays in
// its directory.
func withContents(patterns []string) []string {
	out := slices.Clone(patterns)
	for _, p := range patterns {
		dir := strings.TrimSuffix(p, "/")
		if last := path.Base(dir); dir != p || last != "*" && last != "**" {
			out = append(out, dir+"/**")
		}
	}
	return unique(out)
}

// patternsBelow turns Git glob patterns into ones that match the same files
// from inside a directory. There are none if nothing in it can match.
func patternsBelow(patterns []string, dir string) []string {
	var out []string
	for _, p := range patterns {
		rest := [][]string{strings.Split(strings.TrimSuffix(p, "/"), "/")}
		for name := range strings.SplitSeq(dir, "/") {
			var next [][]string
			for _, r := range rest {
				next = append(next, enter(r, name)...)
			}
			rest = next
		}
		for _, r := range rest {
			out = append(out, strings.Join(r, "/"))
		}
	}
	return unique(out)
}

// enter matches the front of a pattern with one directory name and returns
// what can follow it.
func enter(pattern []string, name string) [][]string {
	first, rest := pattern[0], pattern[1:]
	if first == "**" {
		if len(rest) == 0 {
			return [][]string{pattern}
		}
		return append([][]string{pattern}, enter(rest, name)...) // it matches no directories too
	}
	// Go knows Git's patterns within one name, except [!a] and [[:class:]].
	match, err := path.Match(strings.ReplaceAll(first, "[!", "[^"), name)
	if !match && err == nil && !strings.Contains(first, "[:") {
		return nil
	}
	if len(rest) == 0 { // the pattern names the directory, so everything in it
		return [][]string{{"**"}}
	}
	return [][]string{rest}
}

// blob is one version of a file. The ID is empty if there is no file.
type blob struct{ name, id, mode string }

// diff lists what differs from the first commit or tree in args, with the ID
// of the other side. For plain git diff, that side is on disk and has no ID.
func (c *checkout) diff(ctx context.Context, dir string, specs []string, args ...string) ([]blob, error) {
	// The agent, or its owner, may have set defaults for these in Git config.
	all := append([]string{args[0], "--raw", "-z", "--no-abbrev", "--no-relative", "--no-renames", "--no-ext-diff", "--no-textconv", "--ignore-submodules=dirty"}, args[1:]...)
	out, err := c.gitFiltered(ctx, dir, append(append(all, "--"), specs...)...)
	if err != nil {
		return nil, err
	}
	var blobs []blob
	var touched []string          // may only have a new time
	before := map[string]string{} // the IDs of those
	fields := strings.Split(out, "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		f := strings.Fields(fields[i]) // :mode mode ID ID status
		if len(f) != 5 {
			return nil, fmt.Errorf("git %s in %s printed %q", args[0], dir, fields[i])
		}
		id := f[3]
		if strings.Trim(id, "0") == "" {
			id = ""
			if f[4] == "M" && f[0] == ":"+f[1] {
				touched = append(touched, fields[i+1])
				before[fields[i+1]] = f[2]
			}
		}
		blobs = append(blobs, blob{fields[i+1], id, f[1]})
	}
	// Git tells those apart only if it may write the index.
	now, err := c.blobIDs(ctx, touched, before)
	return slices.DeleteFunc(blobs, func(b blob) bool { return before[b.name] != "" && before[b.name] == now[b.name] }), err
}

// tree returns commit, or before the first one the empty tree.
func (c *checkout) tree(ctx context.Context, commit string) (string, error) {
	if commit != "" {
		return commit, nil
	}
	return git(ctx, c.root, "hash-object", "-t", "tree", "/dev/null")
}

// blobIDs returns the IDs that files on disk would get if they were staged. A
// clean filter or line end conversion can make that another ID than their
// bytes have, so Git is asked about each file that isn't as it was staged.
func (c *checkout) blobIDs(ctx context.Context, names []string, staged map[string]string) (map[string]string, error) {
	ids := map[string]string{}
	var ask []string
	for _, name := range unique(names) {
		file := filepath.Join(c.root, name)
		info, err := os.Lstat(file)
		switch {
		case missing(err):
			ids[name] = ""
			continue
		case errors.Is(err, fs.ErrPermission):
			ids[name] = unreadable
			continue
		case err != nil:
			return nil, err
		case info.IsDir():
			sub, err := checkoutAt(ctx, file)
			if err != nil {
				return nil, err
			}
			if ids[name] = staged[name]; sub != nil {
				if ids[name], err = headCommit(ctx, file); err != nil {
					return nil, err
				}
			}
			continue
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(file)
			if err != nil {
				return nil, err
			}
			ids[name] = c.blobID([]byte(target))
			continue
		case !info.Mode().IsRegular():
			continue // Git can't store it
		}
		id, err := c.hashFile(file, info.Size())
		if errors.Is(err, fs.ErrPermission) {
			ids[name] = unreadable
			continue
		}
		if err != nil {
			return nil, err
		}
		if ids[name] = id; id != "" && id == staged[name] {
			continue
		}
		ask = append(ask, name)
	}
	if len(ask) == 0 {
		return ids, nil
	}
	var in strings.Builder
	for _, name := range ask {
		in.WriteString(quotePath(name) + "\n")
	}
	out, message, err := c.filtered(ctx, c.root, in.String(), "hash-object", "--stdin-paths")
	if err != nil {
		return nil, err
	}
	answers := strings.Fields(out)
	if message != "" || len(answers) != len(ask) {
		return nil, fmt.Errorf("git hash-object in %s: %s", c.root, message)
	}
	for i, name := range ask {
		ids[name] = answers[i]
	}
	return ids, nil
}

// unreadable stands for the ID of a file that Mola may not read. It is unlike
// any other, so committing such a file counts as a change.
const unreadable = "unreadable"

// hashFile returns the ID for a file as it is on disk, or none if it is large.
func (c *checkout) hashFile(path string, size int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if size > maxHashed {
		return "", nil
	}
	data, err := io.ReadAll(f)
	return c.blobID(data), err
}

func (c *checkout) blobID(data []byte) string {
	h := sha1.New()
	if c.format == "sha256" {
		h = sha256.New()
	}
	fmt.Fprintf(h, "blob %d\x00", len(data))
	h.Write(data)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// quotePath writes a name for a Git command that reads one per line.
func quotePath(name string) string {
	if !strings.Contains(name, "\n") && !strings.HasPrefix(name, `"`) {
		return name
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(name) + `"`
}
