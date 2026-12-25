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

// Git runs a filter for each file that it reads as it would be committed, or
// checks out, and a repository's own config can say what program that is. An
// agent can write such a config, in a repository that it makes inside its workdir
// if not in the checkout's own, and Mola's Git runs without the agent's limits. So
// only filters that were set up before the call, or outside any repository, run.

// filters are what config says about filters and what they start: values by key,
// such as filter.lfs.clean.
type filters map[string]string

// isFilter reports whether a key is one of these. Git LFS goes by the config of
// the repository that it runs in. It starts extensions and, to download files,
// transfer agents, ssh and whatever asks for a password. It writes to the
// directory lfs.storage, and leaves files that it was told to exclude as they
// are in Git. Newer versions of Git also take hooks from config.
func isFilter(key string) bool {
	what := key[strings.LastIndex(key, ".")+1:]
	switch section, rest, _ := strings.Cut(strings.ToLower(key), "."); section {
	case "filter":
		return slices.Contains([]string{"clean", "smudge", "process", "required"}, what)
	case "lfs":
		return isExtension(key) && (what == "clean" || what == "smudge") || strings.HasPrefix(rest, "customtransfer.") ||
			slices.Contains([]string{"storage", "fetchinclude", "fetchexclude"}, rest)
	case "core":
		return what == "sshcommand" || what == "askpass"
	case "credential":
		return what == "helper"
	case "hook":
		return true
	}
	return false
}

func isExtension(key string) bool {
	return strings.HasPrefix(strings.ToLower(key), "lfs.extension.")
}

// add adds an entry of Git config, if it is about filters.
func (f filters) add(entry string) {
	key, value, ok := strings.Cut(entry, "\n")
	if !ok {
		value = "true"
	}
	if strings.HasSuffix(key, ".helper") {
		value = f[key] + value + "\n" // Git asks all of them
	}
	if isFilter(key) {
		f[key] = value
	}
}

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
		own, _, err := c.filters(ctx)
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

// filters returns those in the repository's own config, and those that the owner
// set up for every repository.
func (c *checkout) filters(ctx context.Context) (own, everywhere filters, err error) {
	config, err := c.config(ctx)
	if err == nil && config.message != "" {
		err = fmt.Errorf("git config in %s: %s", c.root, config.message)
	}
	return config.own, config.everywhere, err
}

// overrides is the environment that holds the filters in c's config to what is
// trusted, whatever it says now, and turns off the others. off has the names of
// the filters that then lack their program: clean, or smudge for checking files
// out.
func (c *checkout) overrides(ctx context.Context, program string) (env []string, off map[string]bool, err error) {
	all, _ := ctx.Value(trustedKey{}).(map[string]filters)
	trusted := all[c.common]
	own, everywhere, err := c.filters(ctx)
	if err != nil {
		return nil, nil, err
	}
	known := maps.Clone(everywhere)
	maps.Copy(known, trusted)
	keys := maps.Clone(own)
	maps.Copy(keys, trusted)
	off = map[string]bool{}
	// Not with -c, which can't name a filter with = in it. The owner's own
	// settings of this kind come first.
	n, _ := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT"))
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		value, ok := known[key]
		dot := strings.LastIndex(key, ".")
		name, what := key[:dot], key[dot+1:]
		switch {
		case strings.HasPrefix(key, "hook."): // core.hooksPath doesn't turn these off
			key, value = name+".enabled", "false"
		case what == "helper":
			if own[key] == trusted[key] {
				continue
			}
			value = "" // makes Git forget all of them
		case ok:
		case what == "required":
			value = "false"
		case isExtension(key):
			value = "cat" // LFS fails without a program, and leaves out one that changes nothing
			off["lfs"] = off["lfs"] || what == program
		case (what == program || what == "process") && known[name+"."+program]+known[name+".process"] == "":
			off[strings.TrimPrefix(name, "filter.")] = true
		}
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", n, key), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", n, value))
		n++
	}
	return append(env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", n)), off, nil
}

// quiet is the environment for a Git that makes or removes files of c. Like one
// that only reads, it runs no hook, file monitor or untrusted filter, and
// fetches nothing.
func (c *checkout) quiet(ctx context.Context) ([]string, error) {
	env, _, err := c.overrides(ctx, "smudge")
	return append(env, "GIT_OPTIONAL_LOCKS=0", "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=",
		gitConfig("core.fsmonitor=false", "core.hooksPath=/dev/null", "diff.autoRefreshIndex=false")), err
}

// needs returns an error if one of names needs a filter that is turned off.
func (c *checkout) needs(ctx context.Context, program string, names []string) error {
	_, off, err := c.overrides(ctx, program)
	if err != nil {
		return err
	}
	found, err := c.filteredBy(ctx, off, names)
	for _, name := range slices.Sorted(maps.Keys(found)) {
		return fmt.Errorf("%s needs the Git filter %s, which is turned off, because Mola didn't know it when the first agent with limits started. Set it up before the flow, or in a before hook of that agent. If Mola couldn't know the repository then, for example because a workdir is a template, list it under repos: in mola.yaml", name, found[name])
	}
	return err
}

// filtered is runGit in dir, which is in c, for a command that reads files on
// disk as they would be committed. It must not let Git look into submodules,
// which have config of their own.
func (c *checkout) filtered(ctx context.Context, dir, stdin string, args ...string) (out, message string, err error) {
	env, _, err := c.overrides(ctx, "clean")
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
	_, off, err := c.overrides(ctx, "clean")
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
