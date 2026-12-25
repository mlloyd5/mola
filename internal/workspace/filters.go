package workspace

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
)

// Git runs a clean filter for each file whose content it needs, and a
// repository's own config can say what program that is. An agent can write such
// a config, in a repository that it makes inside its workdir if not in the
// checkout's own, and Mola's Git runs without the agent's limits. So only
// filters that were set up before the call, or outside any repository, run.

// filters are what config says about clean filters: values by key, such as
// filter.lfs.clean. Git LFS starts programs of its own, which it also finds in
// the config of the repository that it runs in: lfs.extension.<name>.clean. Its
// filter writes to the directory lfs.storage.
type filters map[string]string

// trustedKey is for the filters that may run, by the Git directory that all
// worktrees of a repository share.
type trustedKey struct{}

// trusting returns a context in which filtered runs the filters that the
// checkouts' own config has now.
func trusting(ctx context.Context, repos ...*checkout) (context.Context, error) {
	trusted := map[string]filters{}
	for _, c := range repos {
		if c == nil {
			continue
		}
		own, _, err := readFilters(ctx, c.root)
		if err != nil {
			return nil, err
		}
		if trusted[c.common] == nil {
			trusted[c.common] = filters{}
		}
		maps.Copy(trusted[c.common], own)
	}
	return context.WithValue(ctx, trustedKey{}, trusted), nil
}

// readFilters returns the filters in the config of the repository at dir, and
// those that the owner set up for every repository.
func readFilters(ctx context.Context, dir string) (own, everywhere filters, err error) {
	out, err := git(ctx, dir, "config", "--list", "--show-scope", "-z")
	if err != nil {
		return nil, nil, err
	}
	own, everywhere = filters{}, filters{}
	fields := strings.Split(out, "\x00") // scope, then the key and value on lines of their own
	for i := 0; i+1 < len(fields); i += 2 {
		key, value, _ := strings.Cut(fields[i+1], "\n")
		what := key[strings.LastIndex(key, ".")+1:]
		if !(strings.HasPrefix(key, "filter.") && slices.Contains([]string{"clean", "process", "required"}, what) || isExtension(key) && what == "clean" || key == "lfs.storage") {
			continue
		}
		if fields[i] == "local" || fields[i] == "worktree" {
			own[key] = value
		} else {
			everywhere[key] = value
		}
	}
	return own, everywhere, nil
}

func isExtension(key string) bool {
	return strings.HasPrefix(strings.ToLower(key), "lfs.extension.")
}

// overrides is the environment that turns off the filters in c's config that
// aren't trusted, or puts them back as they were. off has the names of those that
// are off.
func (c *checkout) overrides(ctx context.Context) (env []string, off map[string]bool, err error) {
	all, _ := ctx.Value(trustedKey{}).(map[string]filters)
	trusted := all[c.common]
	own, everywhere, err := readFilters(ctx, c.root)
	if err != nil {
		return nil, nil, err
	}
	off = map[string]bool{}
	changed, now := filters{}, everywhere
	for key, value := range own {
		want, ok := trusted[key]
		if !ok {
			want, ok = everywhere[key]
		}
		switch {
		case ok:
		case strings.HasSuffix(key, ".required"):
			want = "false"
		case isExtension(key):
			want = "cat" // LFS fails without a program, and leaves out one that changes nothing
			off["lfs"] = true
		}
		if value != want {
			changed[key] = want
		}
		now[key] = want
	}
	for key := range changed {
		name, isFilter := strings.CutPrefix(key[:strings.LastIndex(key, ".")], "filter.")
		if isFilter && !strings.HasSuffix(key, ".required") && now["filter."+name+".clean"]+now["filter."+name+".process"] == "" {
			off[name] = true
		}
	}
	if len(changed) == 0 {
		return nil, off, nil
	}
	// Not with -c, which can't name a filter with = in it. The owner's own
	// settings of this kind come first.
	n, _ := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT"))
	for _, key := range slices.Sorted(maps.Keys(changed)) {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", n, key), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", n, changed[key]))
		n++
	}
	return append(env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", n)), off, nil
}

// filtered is runGit in dir, which is in c, for a command that reads files on
// disk as they would be committed. It must not let Git look into submodules,
// which have config of their own.
func (c *checkout) filtered(ctx context.Context, dir, stdin string, args ...string) (out, message string, err error) {
	env, _, err := c.overrides(ctx)
	if err != nil {
		return "", "", err
	}
	return runGitWith(ctx, dir, stdin, env, args...)
}

// gitFiltered is git for such a command.
func (c *checkout) gitFiltered(ctx context.Context, dir string, args ...string) (string, error) {
	out, message, err := c.filtered(ctx, dir, "", args...)
	return finished(dir, args, out, message, err)
}

// unfiltered returns those of entries whose filter is turned off. Git takes such
// a file for changed until something that does run the filter refreshes the
// index, though its bytes are the same.
func (c *checkout) unfiltered(ctx context.Context, entries []entry) ([]entry, error) {
	_, off, err := c.overrides(ctx)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.id != "" { // tracked, and not in conflict
			names = append(names, e.name)
		}
	}
	found, err := c.filteredBy(ctx, off, names)
	return slices.DeleteFunc(slices.Clone(entries), func(e entry) bool { return e.id == "" || found[e.name] == "" }), err
}

// filteredBy returns the filter of each file that has one of filters.
func (c *checkout) filteredBy(ctx context.Context, filters map[string]bool, names []string) (map[string]string, error) {
	if len(filters) == 0 || len(names) == 0 {
		return nil, nil
	}
	args := []string{"check-attr", "-z", "--stdin", "filter"}
	out, message, err := runGit(ctx, c.root, strings.Join(names, "\x00")+"\x00", args...)
	if out, err = finished(c.root, args, out, message, err); err != nil {
		return nil, err
	}
	found := map[string]string{}
	fields := strings.Split(out, "\x00") // name, "filter" and its value
	for i := 0; i+2 < len(fields); i += 3 {
		if filters[fields[i+2]] {
			found[fields[i]] = fields[i+2]
		}
	}
	return found, nil
}
