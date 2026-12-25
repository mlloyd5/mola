package workspace

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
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
	args := append([]string{"status", "--porcelain", "--untracked-files=normal", "--", ":(top)", otherCheckouts}, exclude(repo, realPath(state))...)
	status, err := git(ctx, repo.root, args...)
	return head, status != "", err
}

// ErrNoFile is what CountLines returns for a name that isn't a file's.
var ErrNoFile = errors.New("there is no such file")

// CountLines finds the file that someone who works in dir calls name, and
// counts its lines. name can be absolute, or relative to dir or to the top of
// its checkout, as in a diff. The path it returns is relative to the top. A
// file that only the last commit still has counts too: its removal can be what
// name is about. Nothing outside the checkout is read.
func CountLines(ctx context.Context, dir, name string) (path string, lines int, err error) {
	if name == "" || strings.ContainsAny(name, "\x00\n") {
		return "", 0, ErrNoFile
	}
	top := Top(dir)
	var paths []string
	if filepath.IsAbs(name) {
		name = filepath.Join(realPath(filepath.Dir(name)), filepath.Base(name))
		if name, err = filepath.Rel(top, name); err != nil {
			return "", 0, ErrNoFile
		}
	} else if below, err := filepath.Rel(top, realPath(dir)); err == nil {
		paths = append(paths, filepath.Join(below, name))
	}
	for _, p := range unique(append(paths, filepath.Clean(name))) {
		if filepath.IsLocal(p) && p != "." {
			if lines, err = countIn(top, p); err == nil {
				return p, lines, nil
			}
			if text, err := committed(ctx, top, p); err != nil {
				return "", 0, err
			} else if text != "" {
				return p, strings.Count(strings.TrimSuffix(text, "\n"), "\n") + 1, nil
			}
		}
	}
	return "", 0, ErrNoFile
}

// committed is readCommitted for a directory that may be outside Git.
func committed(ctx context.Context, top, path string) (string, error) {
	if in, err := InGit(ctx, top); err != nil || !in {
		return "", err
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
	if info, err := root.Stat(path); err != nil || !info.Mode().IsRegular() {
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
