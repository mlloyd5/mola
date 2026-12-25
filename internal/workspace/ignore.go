package workspace

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
)

// ignoreRules are the rules by which a checkout ignored files before the call.
// An agent can add a rule for its own new file, so Git's answer after the call
// says little.
type ignoreRules struct {
	root   string
	files  map[string]string // the text of each .gitignore, by name
	info   string            // the text of info/exclude
	global string            // core.excludesFile
}

func readIgnoreRules(ctx context.Context, repo *checkout, leaveOut []string) (*ignoreRules, error) {
	r := &ignoreRules{root: repo.root, files: map[string]string{}}
	entries, err := lsFiles(ctx, repo.root, []string{"--others"}, append([]string{":(top,glob)**/.gitignore"}, leaveOut...))
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if text, ok := readRegular(filepath.Join(repo.root, e.name)); ok {
			r.files[e.name] = text
		}
	}
	r.info, _ = readRegular(filepath.Join(repo.common, "info", "exclude"))
	global, _, err := tryGit(ctx, repo.root, "config", "--path", "--get", "core.excludesFile")
	if r.global = strings.TrimRight(global, "\n"); r.global != "" && !filepath.IsAbs(r.global) {
		r.global = filepath.Join(repo.root, r.global)
	}
	return r, err
}

// same reports whether both have the same rules.
func (r *ignoreRules) same(other *ignoreRules) bool {
	return maps.Equal(r.files, other.files) && r.info == other.info && r.global == other.global
}

// readRegular reads a file as Git reads its rules: it doesn't follow links.
func readRegular(path string) (string, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxHashed {
		return "", false
	}
	data, err := os.ReadFile(path)
	return string(data), err == nil
}

// ignored returns those of names that the rules cover. Git decides, in an empty
// repository with the same rules. The files needn't be there for that.
func (r *ignoreRules) ignored(ctx context.Context, names []string) (map[string]bool, error) {
	if len(names) == 0 {
		return nil, nil
	}
	dir, err := os.MkdirTemp("", "mola-ignore-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if _, err := git(ctx, dir, "init", "-q", "--template="); err != nil {
		return nil, err
	}
	files := map[string]string{filepath.Join(".git", "info", "exclude"): r.info}
	for name, text := range r.files {
		files[name] = text
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	for name, text := range files {
		if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			return nil, err
		}
		if err := root.WriteFile(name, []byte(text), 0o600); err != nil {
			return nil, err
		}
	}
	var config []string
	if r.global != "" {
		config = []string{"-c", "core.excludesFile=" + r.global}
	}
	return checkIgnore(ctx, dir, names, config...)
}

// checkIgnore returns those of names that the checkout at dir ignores.
func checkIgnore(ctx context.Context, dir string, names []string, config ...string) (map[string]bool, error) {
	if len(names) == 0 {
		return nil, nil
	}
	args := append(config, "check-ignore", "--no-index", "-z", "--stdin")
	list, message, err := runGit(ctx, dir, strings.Join(names, "\x00")+"\x00", args...)
	if err != nil {
		return nil, err
	}
	if message != "" && message != "git exited 1" { // 1 is for no match
		return nil, fmt.Errorf("git check-ignore in %s: %s", dir, message)
	}
	out := map[string]bool{}
	for name := range strings.SplitSeq(strings.TrimSuffix(list, "\x00"), "\x00") {
		if name != "" {
			out[name] = true
		}
	}
	return out, nil
}
