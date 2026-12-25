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

// filtered is runGit for a command that reads files on disk as they would be
// committed. A filter that isn't trusted is turned off, or put back as it was.
func filtered(ctx context.Context, dir, stdin string, args ...string) (out, message string, err error) {
	own, everywhere, err := readFilters(ctx, dir)
	if err != nil {
		return "", "", err
	}
	trusted, _ := ctx.Value(trustedKey{}).(filters)
	// Not with -c, which can't name a filter with = in it. The owner's own
	// settings of this kind come first.
	n, _ := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT"))
	var env []string
	for _, key := range slices.Sorted(maps.Keys(own)) {
		want, ok := trusted[key]
		if !ok {
			want, ok = everywhere[key]
		}
		if !ok && strings.HasSuffix(key, ".required") {
			want = "false"
		}
		if own[key] != want {
			env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", n, key), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", n, want))
			n++
		}
	}
	if len(env) > 0 {
		env = append(env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", n))
	}
	return runGitWith(ctx, dir, stdin, env, args...)
}

// gitFiltered is git for such a command.
func gitFiltered(ctx context.Context, dir string, args ...string) (string, error) {
	out, message, err := filtered(ctx, dir, "", args...)
	return finished(dir, args, out, message, err)
}
