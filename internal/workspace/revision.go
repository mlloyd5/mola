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
)

// Revision returns the last commit of the checkout that holds dir and whether
// there are changes it doesn't have, untracked files included. Outside Git
// both are empty. Mola's own state directory doesn't count.
func Revision(ctx context.Context, dir, state string) (head string, dirty bool, err error) {
	repo, err := findCheckout(ctx, dir)
	if err != nil || repo == nil {
		return "", false, err
	}
	if head, err = headCommit(ctx, repo.root); err != nil {
		return "", false, err
	}
	if ctx, err = trusting(ctx, repo); err != nil {
		return "", false, err
	}
	dirty, err = repo.dirty(ctx, exclude(repo, realPath(state)))
	return head, dirty, err
}

// dirty reports changes that aren't committed, also in submodules. Git would
// look into those itself, but run whatever filters their config names.
func (c *checkout) dirty(ctx context.Context, leaveOut []string) (bool, error) {
	args := append([]string{"status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=dirty", "--", ":(top)", otherCheckouts}, leaveOut...)
	status, err := gitFiltered(ctx, c.root, args...)
	if err != nil || status != "" {
		return status != "", err
	}
	entries, err := lsFiles(ctx, c.root, nil, nil)
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if e.mode != submoduleMode {
			continue
		}
		sub, err := checkoutAt(ctx, filepath.Join(c.root, e.name))
		if err != nil {
			return false, err
		}
		if sub == nil {
			continue
		}
		if yes, err := sub.dirty(ctx, nil); err != nil || yes {
			return yes, err
		}
	}
	return false, nil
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
