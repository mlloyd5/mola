package workspace

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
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
// such as filter.lfs.clean, in Git's order.
type filters map[string][]string

// isFilter reports whether a key is one of these. Git LFS goes by the config of
// the repository that it runs in. It starts extensions and, to download files,
// transfer agents, ssh and whatever asks for a password. It writes to the
// directory lfs.storage, and leaves files that it was told to exclude, or failed
// to download, as they are in Git. Newer versions of Git also take hooks from
// config, and attributes from the tree that attr.tree names.
func isFilter(key string) bool {
	what := key[strings.LastIndex(key, ".")+1:]
	switch section, rest, _ := strings.Cut(strings.ToLower(key), "."); section {
	case "filter":
		return slices.Contains([]string{"clean", "smudge", "process", "required"}, what)
	case "lfs":
		return isExtension(key) && (what == "clean" || what == "smudge") || strings.HasPrefix(rest, "customtransfer.") ||
			slices.Contains([]string{"storage", "fetchinclude", "fetchexclude", "skipdownloaderrors"}, rest)
	case "core":
		return what == "sshcommand" || what == "askpass"
	case "attr":
		return rest == "tree"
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
	if isFilter(key) {
		f[key] = append(f[key], value)
	}
}

// of returns the values of key that count: the last one, but Git asks every
// credential helper.
func (f filters) of(key string) []string {
	if strings.HasSuffix(key, ".helper") {
		return f[key]
	}
	return f[key][max(len(f[key])-1, 0):]
}

// trustedKey is for what is trusted.
type trustedKey struct{}

// trusting returns a context in which filtered runs the filters that the
// checkouts' own config has now.
func trusting(ctx context.Context, repos ...*checkout) (context.Context, error) {
	t := &Trust{}
	err := t.learn(ctx, repos...)
	return t.Begin(ctx, false), err
}

// filters is config, or an error if Git can't read it.
func (c *checkout) filters(ctx context.Context) (config, error) {
	now, err := c.config(ctx)
	if err == nil && now.message != "" {
		err = fmt.Errorf("git config in %s: %s", c.root, now.message)
	}
	return now, err
}

// changed returns the keys whose setting in c isn't trusted or is gone, or isn't
// as it was before the first agent with limits, also if the new value is one that
// was known from elsewhere. Where there was none, the owner may add one to their
// own config. before has the settings from then.
func (c *checkout) changed(ctx context.Context) (keys map[string]bool, before filters, err error) {
	t, _ := ctx.Value(trustedKey{}).(trusted)
	now, err := c.filters(ctx)
	if err != nil {
		return nil, nil, err
	}
	trusts := func(key string, values []string) bool {
		return !slices.ContainsFunc(values, func(v string) bool {
			return !slices.Contains(t[c.common][key], v) && !slices.Contains(now.outside[key], v)
		})
	}
	before = filters{}
	maps.Copy(before, t[c.root])
	maps.DeleteFunc(before, func(key string, _ []string) bool { return !trusts(key, before.of(key)) })
	all := maps.Clone(now.own) // a hook can be in an include that isn't in effect here
	maps.Copy(all, now.here)
	maps.Copy(all, before)
	compare := t[c.root] != nil && t[ours+c.root] == nil
	keys = map[string]bool{}
	for key := range all {
		here, was := now.here.of(key), before.of(key)
		added := len(was) == 0 && !slices.ContainsFunc(here, func(v string) bool { return !slices.Contains(now.outside[key], v) })
		if strings.HasPrefix(key, "hook.") || !trusts(key, here) || (len(here) == 0 || compare && !added) && !slices.Equal(here, was) {
			keys[key] = true
		}
	}
	return keys, before, nil
}

// overrides is the environment that turns off what changed in the config of c, or
// of the checkout that c came from. It leaves alone the rest, so that Git decides
// what applies. off has the names of the filters that then lack their program,
// also because it is gone: smudge for a Git that writes files, or clean for one
// that only compares them. For the second, what changed or is gone is as it was in
// c before, or files that nobody touched would look changed.
func (c *checkout) overrides(ctx context.Context, program string, from ...*checkout) (env []string, off map[string]bool, err error) {
	changed, before, err := c.changed(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, source := range from {
		more, _, err := source.changed(ctx)
		if err != nil {
			return nil, nil, err
		}
		maps.Copy(changed, more)
	}
	off = map[string]bool{}
	// Not with -c, which can't name a filter with = in it. The owner's own
	// settings of this kind come first.
	n, _ := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT"))
	set := func(key, value string) {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", n, key), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", n, value))
		n++
	}
	for _, key := range slices.Sorted(maps.Keys(changed)) {
		was := before.of(key)
		dot := strings.LastIndex(key, ".")
		name, what := key[:dot], key[dot+1:]
		filter := strings.TrimPrefix(name, "filter.")
		switch {
		case strings.HasPrefix(key, "hook."): // core.hooksPath doesn't turn these off
			set(name+".enabled", "false")
		case what == "helper":
			set(key, "") // makes Git forget all of them
		case program == "clean" && len(was) > 0:
			set(key, was[0])
		case what == "required":
			set(key, "false")
			if program == "smudge" { // Git would write a file as it is if the filter fails
				off[filter] = true
			}
		case what == "skipdownloaderrors":
			set(key, "false")
		case isExtension(key):
			set(key, "cat") // LFS fails without a program, and leaves out one that changes nothing
			off["lfs"] = off["lfs"] || what == program
		default:
			set(key, "")
			// With a process, also one that is empty, Git runs no other program.
			if what == "process" || what == program && (program == "smudge" || len(before[name+".process"]) == 0) {
				off[filter] = true
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(off)) {
		// Or Git stops at a file that only gets compared.
		set("filter."+name+".required", "false")
	}
	return append(env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", n)), off, nil
}

// quiet adds to the environment for a Git that makes or removes files. Like one
// that only reads, it runs no hook or file monitor, and fetches nothing.
func quiet(env []string) []string {
	return append(env, "GIT_OPTIONAL_LOCKS=0", "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=",
		gitConfig("core.fsmonitor=false", "core.hooksPath=/dev/null", "diff.autoRefreshIndex=false"))
}

// needs returns an error if one of names needs a filter that is turned off.
func (c *checkout) needs(ctx context.Context, program string, names []string) error {
	_, off, err := c.overrides(ctx, program)
	if err != nil {
		return err
	}
	found, err := c.filteredBy(ctx, off, names, "")
	return errors.Join(refuse(found), err)
}

// refuse returns an error that names the first file in found, and its filter.
func refuse(found map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(found)) {
		return fmt.Errorf("%s needs the Git filter %s, which is turned off, because the filter's setting changed during the run, or Mola didn't know it when the first agent with limits started. Set it up before the flow, or in a before hook of that agent. If Mola couldn't know the repository then, for example because a workdir is a template, list it under repos: in mola.yaml", name, found[name])
	}
	return nil
}

// canWrite returns an error if a file that Git is about to write needs one of the
// filters in off: a file of the last commit, or with a patch one that it changes.
// Those aren't on disk yet, nor are the attributes that go with them, so an index
// of its own has them.
func (c *checkout) canWrite(ctx context.Context, env []string, off map[string]bool, patch []byte) error {
	if len(off) == 0 {
		return nil
	}
	index := filepath.Join(c.gitDir, "mola-index")
	defer os.Remove(index)
	git := func(stdin string, args ...string) (string, error) {
		out, message, err := runGitWith(ctx, c.root, stdin, append(slices.Clone(env), "GIT_INDEX_FILE="+index), args...)
		return finished(c.root, args, out, message, err)
	}
	_, err := git("", "read-tree", "HEAD")
	if err != nil {
		return err
	}
	from := "HEAD"
	if len(patch) > 0 {
		_, err = git(string(patch), "apply", "--cached", "--whitespace=nowarn", "-")
	} else {
		from, err = c.tree(ctx, "")
	}
	if err != nil {
		return err
	}
	out, err := git("", "diff-index", "--cached", "--raw", "-z", "--no-renames", "--diff-filter=d", from)
	if err != nil {
		return err
	}
	var names []string
	fields := strings.Split(out, "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		if f := strings.Fields(fields[i]); len(f) > 1 && strings.HasPrefix(f[1], "100") { // no link or submodule
			names = append(names, fields[i+1])
		}
	}
	found, err := c.filteredBy(ctx, off, names, index)
	if err != nil || len(found) == 0 {
		return err
	}
	if sparse, _, _ := tryGit(ctx, c.root, "config", "--type=bool", "core.sparseCheckout"); sparse == "true\n" && len(patch) == 0 {
		// Before 2.41, Git can't say which files it leaves out.
		written, message, err := runGit(ctx, c.root, strings.Join(slices.Collect(maps.Keys(found)), "\x00"), "sparse-checkout", "check-rules", "-z")
		if err != nil {
			return err
		}
		if message == "" {
			names = strings.Split(written, "\x00")
			maps.DeleteFunc(found, func(name, _ string) bool { return !slices.Contains(names, name) })
		}
	}
	return refuse(found)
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
	found, err := c.filteredBy(ctx, off, names, "")
	return slices.DeleteFunc(slices.Clone(entries), func(e entry) bool { return e.id == "" || found[e.name] == "" }), err
}

// filteredBy returns the filter of each file that has one of filters. It goes by
// the attributes on disk, or by those in index if there is one.
func (c *checkout) filteredBy(ctx context.Context, filters map[string]bool, names []string, index string) (map[string]string, error) {
	if len(filters) == 0 || len(names) == 0 {
		return nil, nil
	}
	args, env := []string{"check-attr", "-z", "--stdin", "filter"}, []string(nil)
	if index != "" {
		args, env = slices.Insert(args, 1, "--cached"), []string{"GIT_INDEX_FILE=" + index}
	}
	out, message, err := runGitWith(ctx, c.root, strings.Join(names, "\x00")+"\x00", env, args...)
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
