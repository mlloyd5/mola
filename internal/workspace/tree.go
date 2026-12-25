package workspace

import (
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
)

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
	named map[item]bool       // files that are here for themselves
	links map[string][]string // what links lead to, with the links
}

func newTree() *tree {
	return &tree{files: map[item]string{}, named: map[item]bool{}, links: map[string][]string{}}
}

// targets lists what links lead to.
func (t *tree) targets() []string { return slices.Sorted(maps.Keys(t.links)) }

// add records a file, or every file in a directory. A missing one leaves no
// entry, so creating it shows as a change.
func (t *tree) add(path string) error { return eachFile(path, t.addFile) }

// set records something about a path that isn't what the file there holds.
func (t *tree) set(path, sum string) { t.setItem(item{"", path}, sum) }

func (t *tree) setItem(i item, sum string) { t.named[i], t.files[i] = true, sum }

// addFile records a file that the rules cover.
func (t *tree) addFile(path string) error {
	t.named[item{"", path}] = true
	return t.record(path)
}

// record adds a file. Where a link points matters, and so does what is there:
// editing a script that a Git hook links to changes the hook.
func (t *tree) record(path string) error {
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
	if below(target, path) {
		return nil
	}
	known := t.links[target]
	t.links[target] = append(known, path)
	if len(known) > 0 {
		return nil
	}
	return eachFile(target, t.record)
}

// changes lists the files that aren't as they were. A link that was made,
// removed or pointed elsewhere is one, but what it leads to isn't, unless that
// changed as well.
func (t *tree) changes(after *tree) ([]item, error) {
	all := differ(t.files, after.files)
	changed := map[string]bool{}
	for _, i := range all {
		changed[i.name] = true
	}
	var out []item
	for _, i := range all {
		old, was := t.files[i]
		if _, is := after.files[i]; !is {
			now, err := fingerprint(i.name)
			if err != nil {
				return out, err
			}
			if now == old {
				continue // only nothing leads there any more
			}
		}
		if !was && !after.named[i] && after.onlyThrough(changed, i.name) {
			continue
		}
		out = append(out, i)
	}
	return out, nil
}

// onlyThrough reports whether every link that leads to path is one of links.
func (t *tree) onlyThrough(links map[string]bool, path string) bool {
	for target, by := range t.links {
		if below(target, path) && slices.ContainsFunc(by, func(link string) bool { return !links[link] }) {
			return false
		}
	}
	return true
}

// eachFile calls do for path, or for every file in it if it is a directory.
// It leaves out what is missing and directories that Mola may not read.
func eachFile(path string, do func(file string) error) error {
	info, err := os.Lstat(path)
	if missing(err) {
		return nil
	}
	if err == nil && !info.IsDir() || errors.Is(err, fs.ErrPermission) {
		return do(path)
	}
	if err != nil {
		return err
	}
	return filepath.WalkDir(path, func(file string, d fs.DirEntry, err error) error {
		if missing(err) || errors.Is(err, fs.ErrPermission) {
			return nil // removed while we looked, or closed to us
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
		return do(file)
	})
}

// fingerprint sums up one file as its kind, a colon and a hash of what it
// holds. It is empty for a missing file and for a directory.
func fingerprint(path string) (string, error) {
	info, err := os.Lstat(path)
	switch {
	case missing(err):
		return "", nil
	case errors.Is(err, fs.ErrPermission):
		return "locked:", nil // in a directory that Mola may not enter
	case err != nil:
		return "", err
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
	switch {
	case missing(err):
		return "", nil
	case errors.Is(err, fs.ErrPermission):
		// Someone else's file, such as one that a container made as root.
		return fmt.Sprintf("locked:%s %d %d", info.Mode(), info.Size(), info.ModTime().UnixNano()), nil
	case err != nil:
		return "", err
	}
	return fmt.Sprintf("%t:%s", info.Mode()&0o111 != 0, hash(data)), nil
}

func hash(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

// missing also covers a path below something that is no longer a directory.
func missing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}
