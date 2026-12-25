package workspace

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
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
// filter.lfs.clean.
type filters map[string]string

type trustedKey struct{}

// trusting returns a context in which filtered runs the filters that the
// checkouts' own config has now.
func trusting(ctx context.Context, repos ...*checkout) (context.Context, error) {
	trusted := filters{}
	for _, c := range repos {
		if c == nil {
			continue
		}
		own, _, err := readFilters(ctx, c.root)
		if err != nil {
			return nil, err
		}
		maps.Copy(trusted, own)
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
		if !strings.HasPrefix(key, "filter.") || !slices.Contains([]string{"clean", "process", "required"}, what) {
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

// overrides is the environment that turns off the filters in the config of the
// repositories at dirs that aren't trusted, or puts them back as they were.
func overrides(ctx context.Context, dirs ...string) ([]string, error) {
	trusted, _ := ctx.Value(trustedKey{}).(filters)
	changed := filters{}
	for _, dir := range dirs {
		own, everywhere, err := readFilters(ctx, dir)
		if err != nil {
			return nil, err
		}
		for key, value := range own {
			want, ok := trusted[key]
			if !ok {
				want, ok = everywhere[key]
			}
			if !ok && strings.HasSuffix(key, ".required") {
				want = "false"
			}
			if value != want {
				changed[key] = want
			}
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}
	// Not with -c, which can't name a filter with = in it. The owner's own
	// settings of this kind come first.
	n, _ := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT"))
	var env []string
	for _, key := range slices.Sorted(maps.Keys(changed)) {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", n, key), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", n, changed[key]))
		n++
	}
	return append(env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", n)), nil
}

// overridesBelow is overrides for a command that also looks into the submodules
// of the checkout at root. Git hands the environment on to those.
func overridesBelow(ctx context.Context, root string) ([]string, error) {
	c, err := checkoutAt(ctx, root)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, fmt.Errorf("%s is not the top of a Git checkout", root)
	}
	if ctx.Value(trustedKey{}) == nil {
		if ctx, err = trusting(ctx, c); err != nil {
			return nil, err
		}
	}
	dirs := []string{c.root}
	for i := 0; i < len(dirs); i++ {
		subs, err := submodules(ctx, dirs[i])
		if err != nil {
			return nil, err
		}
		for _, sub := range subs {
			dirs = append(dirs, sub.root)
		}
	}
	return overrides(ctx, dirs...)
}

// submodules returns the repositories at the places where the index of the
// checkout at root has one.
func submodules(ctx context.Context, root string) ([]*checkout, error) {
	entries, err := lsFiles(ctx, root, nil, nil)
	if err != nil {
		return nil, err
	}
	var subs []*checkout
	for _, e := range entries {
		if e.mode != submoduleMode {
			continue
		}
		sub, err := checkoutAt(ctx, filepath.Join(root, e.name))
		if err != nil {
			return nil, err
		}
		if sub != nil {
			subs = append(subs, sub)
		}
	}
	return subs, nil
}

// filtered is runGit for a command that reads files on disk as they would be
// committed, and doesn't look into submodules.
func filtered(ctx context.Context, dir, stdin string, args ...string) (out, message string, err error) {
	env, err := overrides(ctx, dir)
	if err != nil {
		return "", "", err
	}
	return runGitWith(ctx, dir, stdin, env, args...)
}

// gitBelow is gitFiltered for a command that looks into submodules.
func gitBelow(ctx context.Context, root string, args ...string) (string, error) {
	env, err := overridesBelow(ctx, root)
	if err != nil {
		return "", err
	}
	out, message, err := runGitWith(ctx, root, "", env, args...)
	return finished(root, args, out, message, err)
}

// gitFiltered is git for such a command.
func gitFiltered(ctx context.Context, dir string, args ...string) (string, error) {
	out, message, err := filtered(ctx, dir, "", args...)
	return finished(dir, args, out, message, err)
}
