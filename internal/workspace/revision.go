package workspace

import (
	"bufio"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// Revision returns the last commit of the checkout that holds dir and whether
// there are changes it doesn't have, untracked files included. Outside Git
// both are empty. Mola's own state directory doesn't count, nor what Git is
// told to ignore in submodules.
func Revision(ctx context.Context, dir, state string) (head string, dirty bool, err error) {
	return revision(ctx, dir, state, true)
}

// StrictRevision is Revision that counts what Git is told to ignore in
// submodules as well.
func StrictRevision(ctx context.Context, dir, state string) (head string, dirty bool, err error) {
	return revision(ctx, dir, state, false)
}

func revision(ctx context.Context, dir, state string, asSet bool) (head string, dirty bool, err error) {
	repo, err := findCheckout(ctx, dir)
	if err != nil || repo == nil {
		return "", false, err
	}
	if head, err = headCommit(ctx, repo.root); err != nil {
		return "", false, err
	}
	if ctx.Value(trustedKey{}) == nil {
		if ctx, err = trusting(ctx, repo); err != nil {
			return "", false, err
		}
	}
	specs := append([]string{":(top)", otherCheckouts}, exclude(repo, realPath(state))...)
	dirty, err = repo.dirty(ctx, look{untracked: "normal", asSet: asSet, specs: specs})
	return head, dirty, err
}

// look says which changes count that aren't committed.
type look struct {
	untracked string // as in git status --untracked-files
	ignored   bool   // ignored files too, but not those of submodules
	asSet     bool   // follow what config and .gitmodules say to ignore in submodules
	specs     []string
}

// dirty reports changes that aren't committed, also in submodules.
func (c *checkout) dirty(ctx context.Context, l look) (bool, error) {
	args := []string{"status", "--porcelain", "-z", "--no-renames", "--untracked-files=" + l.untracked, "--ignore-submodules=dirty"}
	if l.ignored {
		args = append(args, "--ignored")
	}
	status, err := c.gitFiltered(ctx, c.root, append(append(args, "--"), l.specs...)...)
	if err != nil {
		return false, err
	}
	if status != "" {
		ignore, err := c.ignoreIn(ctx, l)
		if err != nil {
			return false, err
		}
		for line := range strings.SplitSeq(strings.TrimSuffix(status, "\x00"), "\x00") {
			// A new commit that is staged counts for Git even then.
			if !strings.HasPrefix(line, " M ") || ignore(line[3:]) != "all" {
				return true, nil
			}
		}
	}
	subs, err := c.dirtySubmodules(ctx, l)
	return len(subs) > 0, err
}

// dirtySubmodules returns the submodules that have changes of their own. Git
// would look into them itself, but run what their config names.
func (c *checkout) dirtySubmodules(ctx context.Context, l look) ([]*checkout, error) {
	entries, err := lsFiles(ctx, c.root, nil, l.specs)
	if err != nil {
		return nil, err
	}
	entries = slices.DeleteFunc(entries, func(e entry) bool { return e.mode != submoduleMode })
	if len(entries) == 0 {
		return nil, nil
	}
	ignore, err := c.ignoreIn(ctx, l)
	if err != nil {
		return nil, err
	}
	found, errs := make([]*checkout, len(entries)), make([]error, len(entries))
	var wg sync.WaitGroup
	few := make(chan struct{}, 8) // there can be dozens
	for i, e := range entries {
		in := look{untracked: l.untracked, asSet: l.asSet}
		switch ignore(e.name) {
		case "all", "dirty":
			continue
		case "untracked":
			in.untracked = "no"
		}
		wg.Go(func() {
			few <- struct{}{}
			defer func() { <-few }()
			sub, err := checkoutAt(ctx, filepath.Join(c.root, e.name))
			if err == nil && sub != nil {
				var dirty bool
				if dirty, err = sub.dirty(ctx, in); dirty {
					found[i] = sub
				}
			}
			errs[i] = err
		})
	}
	wg.Wait()
	return slices.DeleteFunc(found, func(sub *checkout) bool { return sub == nil }), errors.Join(errs...)
}

// ignoreIn returns what Git is told to ignore in the submodule at a path: all,
// dirty, untracked, none or "". It finds a submodule's name in .gitmodules, and
// the repository's config comes before what is said there.
func (c *checkout) ignoreIn(ctx context.Context, l look) (func(path string) string, error) {
	if !l.asSet {
		return func(string) string { return "" }, nil
	}
	config, err := git(ctx, c.root, "config", "--list", "-z")
	if err != nil {
		return nil, err
	}
	modules := ""
	if _, ok := readRegular(filepath.Join(c.root, ".gitmodules")); ok {
		if modules, err = git(ctx, c.root, "config", "--file", ".gitmodules", "--list", "-z"); err != nil {
			return nil, err
		}
	}
	set, names := map[string]string{}, map[string]string{}
	for entry := range strings.SplitSeq(modules+"\x00"+config, "\x00") {
		key, value, _ := strings.Cut(entry, "\n")
		set[key] = value
		if name, ok := strings.CutSuffix(key, ".path"); ok && strings.HasPrefix(name, "submodule.") {
			names[value] = name
		}
	}
	return func(path string) string {
		if own, ok := set[names[path]+".ignore"]; ok {
			return own
		}
		return set["diff.ignoresubmodules"]
	}, nil
}

// ErrNoFile is what CountLines returns for a name that isn't a file's.
var ErrNoFile = errors.New("there is no such file")

// CountLines finds the file that someone who works in dir calls name, and
// counts its lines. name can be absolute, or relative to dir or to the top of
// its checkout, as in a diff. The path it returns is relative to the top. A
// file that only the last commit still has counts too: its removal can be what
// name is about. Nothing outside the checkout is read. An error other than
// ErrNoFile says nothing about whether the file exists.
func CountLines(ctx context.Context, dir, name string) (path string, lines int, err error) {
	top := Top(dir)
	for _, p := range Paths(dir, name) {
		lines, diskErr := countIn(top, p)
		if diskErr == nil {
			return p, lines, nil
		}
		text, ok, err := committed(ctx, top, p)
		switch {
		case err != nil:
			return "", 0, err
		case ok && text == "":
			return p, 0, nil
		case ok:
			return p, strings.Count(strings.TrimSuffix(text, "\n"), "\n") + 1, nil
		case !errors.Is(diskErr, ErrNoFile):
			return "", 0, diskErr
		}
	}
	return "", 0, ErrNoFile
}

// Paths lists the files that name can mean for someone who works in dir, the
// likeliest first, as paths from the top of the checkout. None needs to exist.
func Paths(dir, name string) []string {
	if name == "" || strings.ContainsAny(name, "\x00\n") {
		return nil
	}
	top := Top(dir)
	var paths []string
	if filepath.IsAbs(name) {
		rel, err := filepath.Rel(top, filepath.Join(realPath(filepath.Dir(name)), filepath.Base(name)))
		if err != nil {
			return nil
		}
		paths = append(paths, rel)
	} else {
		if below, err := filepath.Rel(top, realPath(dir)); err == nil {
			paths = append(paths, filepath.Join(below, name))
		}
		// The last is a name copied from a diff's header.
		paths = append(paths, filepath.Clean(name), filepath.Clean(WithoutPrefix(name)))
	}
	return slices.DeleteFunc(unique(paths), func(p string) bool { return !filepath.IsLocal(p) || p == "." })
}

// WithoutPrefix cuts what git diff puts before a path: a/ and b/, or one of the
// letters that diff.mnemonicPrefix chooses.
func WithoutPrefix(name string) string {
	if len(name) > 2 && name[1] == '/' && strings.Contains("abciow", name[:1]) {
		return name[2:]
	}
	return name
}

// committed is readCommitted for a directory that may be outside Git.
func committed(ctx context.Context, top, path string) (text string, ok bool, err error) {
	if in, err := InGit(ctx, top); err != nil || !in {
		return "", false, err
	}
	return readCommitted(ctx, top, filepath.ToSlash(path))
}

// countIn opens path below top. os.Root refuses a link that leads elsewhere.
func countIn(top, path string) (int, error) {
	root, err := os.OpenRoot(top)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	// A pipe would block the open.
	if info, err := root.Stat(path); errors.Is(err, fs.ErrPermission) {
		return 0, err
	} else if err != nil || !info.Mode().IsRegular() {
		return 0, ErrNoFile
	}
	f, err := root.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	n, last := 0, byte('\n')
	r := bufio.NewReader(f)
	for {
		b, err := r.ReadByte()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
		if last == '\n' {
			n++
		}
		last = b
	}
	return n, nil
}
