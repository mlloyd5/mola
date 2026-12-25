package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/sys/unix"
)

// plainTree is an attached directory outside Git in which nothing may change.
// Reading all of it could take long, so what the disk says about each file is
// compared, and not what the file holds.
type plainTree struct {
	dir  string
	skip []string // paths that aren't compared, or that Git compares
}

// These bound what a plainTree may have. Git has to start several times for
// each repository.
var (
	maxPlain      = 100_000 // files and directories outside the repositories
	maxPlainRepos = 50
)

// stamp is what the disk says about a file.
type stamp struct {
	what    string // its type, mode, size and modification time, or where it links to
	changed int64  // when any of it, or the content, last changed
	// These change too when something only reads the file: the number of hard
	// links, which some copies add, and when macOS last opened it.
	read string
}

// same reports whether nothing changed the file. A tool can put back the
// modification time, but not the time of the change.
func (s stamp) same(now stamp) bool {
	return s.what == now.what && (s.changed == now.changed || s.read != now.read)
}

// plain returns the tree at dir and the repositories in it. It fails if the
// tree can't be compared.
func (r Rules) plain(ctx context.Context, dir string, works []workTree) (plainTree, []*checkout, error) {
	t := plainTree{dir: dir, skip: append([]string{r.State}, r.Write...)}
	for _, w := range works {
		if w.repo != nil { // the agent may commit, and others fetch
			t.skip = append(t.skip, w.repo.common)
		}
	}
	var repos []*checkout
	n := 0
	err := t.walk(func(path string, d fs.DirEntry, err error) error {
		if err == nil {
			_, err = readStamp(path)
		}
		if missing(err) {
			return nil
		}
		if err != nil {
			return t.refuse(err.Error())
		}
		if d.IsDir() {
			repo, err := checkoutAt(ctx, path)
			if err != nil {
				return err
			}
			if repo != nil {
				if repos = append(repos, repo); len(repos) > maxPlainRepos {
					return t.refuse(fmt.Sprintf("it has more than %d repositories", maxPlainRepos))
				}
				return fs.SkipDir
			}
		}
		if n++; n > maxPlain {
			return t.refuse(fmt.Sprintf("it has more than %d files and directories", maxPlain))
		}
		return ctx.Err()
	})
	for _, c := range repos {
		t.skip = append(t.skip, c.root, c.common)
	}
	return t, repos, err
}

func (t plainTree) refuse(why string) error {
	return fmt.Errorf("the attached directory %s is not in a Git repository, and Mola can't compare it: %s. Put it in Git, or leave it out of the repos of this agent and step", t.dir, why)
}

// walk calls do for everything in t, without following links. After an error
// for a directory that it can't list, it calls do again.
func (t plainTree) walk(do fs.WalkDirFunc) error {
	return filepath.WalkDir(t.dir, func(path string, d fs.DirEntry, err error) error {
		switch {
		case d == nil:
		case slices.Contains(t.skip, path), d.Name() == "worktrees" && filepath.Base(filepath.Dir(path)) == ".claude":
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		case d.Name() == ".DS_Store": // which Finder writes to show a directory
			return nil
		}
		return do(path, d, err)
	})
}

// add records t as it is now. What can't be read any more was made so by the
// call, and shows as a change.
func (t plainTree) add(out map[item]stamp) error {
	return t.walk(func(path string, _ fs.DirEntry, err error) error {
		if err == nil {
			var s stamp
			if s, err = readStamp(path); err == nil {
				out[item{"", path}] = s
			}
		}
		if missing(err) || errors.Is(err, fs.ErrPermission) {
			return nil
		}
		return err
	})
}

func readStamp(path string) (stamp, error) {
	var st unix.Stat_t
	err := unix.Lstat(path, &st)
	for err == unix.EINTR {
		err = unix.Lstat(path, &st)
	}
	if err != nil {
		return stamp{}, &fs.PathError{Op: "lstat", Path: path, Err: err}
	}
	s := stamp{what: fmt.Sprintf("%o", st.Mode)}
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFLNK:
		target, err := os.Readlink(path)
		s.what = "link:" + target
		return s, err
	case unix.S_IFREG:
		opened := make([]byte, 16)
		n, _ := unix.Lgetxattr(path, "com.apple.lastuseddate#PS", opened) // absent on most files
		s.what += fmt.Sprintf(" %d %d", st.Size, st.Mtim.Nano())
		s.changed, s.read = st.Ctim.Nano(), fmt.Sprintf("%d %x", st.Nlink, opened[:max(n, 0)])
	}
	return s, nil
}

// plainChanges lists what was added, removed or changed.
func plainChanges(before, after map[item]stamp) []item {
	var out []item
	for i, s := range before {
		if now, ok := after[i]; !ok || !s.same(now) {
			out = append(out, i)
		}
	}
	for i := range after {
		if _, ok := before[i]; !ok {
			out = append(out, i)
		}
	}
	return out
}
