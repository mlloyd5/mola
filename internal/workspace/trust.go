package workspace

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// Trust says, for one run, what Git may go by in its repositories: the filters,
// hooks and config from just before the first agent with limits started, so also
// what a before hook set up. What comes or changes later can be an agent's: no
// new filter runs, and Mola makes no worktree there. The zero value is ready to
// use, and nil knows nothing.
type Trust struct {
	mu      sync.Mutex
	started bool               // an agent with limits has
	filters map[string]filters // by the Git directory that all worktrees share
	known   map[string]*known  // by the top of the checkout
	broken  []broken
}

// known is a checkout from before the first agent, or one that Mola made.
type known struct {
	*checkout
	source string // the checkout that Mola made this one of
	plan   plan   // what Git goes by here
	before *state // as it was when the first agent started
	err    error  // why there is no telling
}

// broken is a checkout in which a call changed what Git goes by.
type broken struct {
	*checkout
	how string
}

type runKey struct{}

// Begin is for just before an agent starts, after the hooks before it. The
// context that it returns is for all that looks at the workspace because of that
// agent. For the first agent with limits, dirs has to have what later steps use
// as well. Whoever looks there notices if Git can't: such a directory has no
// filters.
func (t *Trust) Begin(ctx context.Context, limited bool, dirs ...string) context.Context {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.started {
		if limited { // the hooks may have changed what these share
			dirs = slices.AppendSeq(dirs, maps.Keys(t.known))
		}
		var repos []*checkout
		for _, dir := range unique(dirs) {
			if c, err := findCheckout(ctx, dir); err == nil && c != nil {
				repos = append(repos, c)
			}
		}
		t.look(ctx, repos...)
		if limited {
			for _, k := range t.known {
				k.record(ctx)
			}
			t.started = true
		}
	}
	return context.WithValue(context.WithValue(ctx, trustedKey{}, maps.Clone(t.filters)), runKey{}, t)
}

// look records the filters of repos as they are now.
func (t *Trust) look(ctx context.Context, repos ...*checkout) {
	if t.known == nil {
		t.known, t.filters = map[string]*known{}, map[string]filters{}
	}
	found := map[string]filters{}
	for _, c := range repos {
		if found[c.common] == nil {
			found[c.common] = filters{}
		}
		if own, _, err := readFilters(ctx, c.root); err == nil {
			maps.Copy(found[c.common], own) // a worktree can have config of its own
		}
		if t.known[c.root] == nil {
			t.known[c.root] = &known{}
		}
		t.known[c.root].checkout = c
	}
	maps.Copy(t.filters, found)
}

// record keeps what Git goes by in k now.
func (k *known) record(ctx context.Context) {
	k.plan = plan{sources: map[string][]string{}}
	k.plan.addControl(k.checkout, nil)
	if k.source == "" {
		k.plan.sources[k.hooks] = k.hookSources(nil)
	} else { // whose hooks run instead, see admit
		k.plan.control = slices.DeleteFunc(k.plan.control, func(path string) bool { return path == k.hooks })
	}
	k.before = newState()
	k.err = k.plan.captureControl(ctx, k.before)
}

// changed says what isn't as it was in k or in the checkouts that it comes from,
// or nothing.
func (t *Trust) changed(ctx context.Context, k *known) string {
	for ; k != nil; k = t.known[k.source] {
		after := newState()
		err := errors.Join(k.err, k.plan.captureControl(ctx, after))
		found, changesErr := k.before.controlChanges(after)
		if err = errors.Join(err, changesErr); err != nil {
			return fmt.Sprintf("Mola could not compare %s with how it was before the first agent: %v", k.root, err)
		}
		if len(found) > 0 {
			var paths []string
			for _, i := range found {
				paths = append(paths, i.name)
			}
			return "these changed after the first agent with limits started: " + strings.Join(paths, ", ") + ". If a step or hook of yours did it, let it run before that agent"
		}
	}
	return ""
}

func (t *Trust) of(common string) filters {
	t.mu.Lock()
	defer t.mu.Unlock()
	return maps.Clone(t.filters[common])
}

// broke records that a call may have changed what Git runs in repos.
func (t *Trust) broke(repos []*checkout, how string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, c := range repos {
		t.broken = append(t.broken, broken{c, how})
	}
}

// BrokenError refuses a new worktree. Creating one runs the hooks and filters of
// its repository, and an agent may have put its own there.
type BrokenError struct{ Repo, How string }

func (e *BrokenError) Error() string {
	return fmt.Sprintf("Mola creates no more worktrees of %s in this run, since that runs its Git hooks and filters, and %s. Look at that, undo it if it is wrong, and start a new run", e.Repo, e.How)
}

// admit returns the checkout at root, of which a worktree is about to be made,
// and where the hooks are that this may run. They are not those of a worktree
// that Mola made, where agents work. It returns a BrokenError if the repository
// isn't as it was before the first agent.
func (t *Trust) admit(ctx context.Context, root string) (c *checkout, hooks string, err error) {
	if c, err = mustFind(ctx, root); err != nil {
		return nil, "", err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, b := range t.broken {
		if b.common == c.common || b.root == c.root {
			return nil, "", &BrokenError{root, b.how}
		}
	}
	if !t.started {
		t.look(ctx, c)
	} else if k := t.known[c.root]; k == nil {
		return nil, "", &BrokenError{root, "Mola saw it for the first time after an agent with limits had started. Set it up before that agent"}
	} else if how := t.changed(ctx, k); how != "" {
		return nil, "", &BrokenError{root, how}
	}
	from := t.known[c.root]
	for from.source != "" {
		from = t.known[from.source]
	}
	source, err := mustFind(ctx, from.root)
	if err != nil {
		return nil, "", err
	}
	return c, source.hooks, nil
}

// made records a worktree that Mola has just made of source.
func (t *Trust) made(ctx context.Context, source *checkout, root string) (*checkout, error) {
	c, err := mustFind(ctx, root)
	if err != nil {
		return nil, err
	}
	own, _, err := readFilters(ctx, c.root)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	all := filters{} // contexts have the old map
	maps.Copy(all, t.filters[c.common])
	maps.Copy(all, own)
	t.filters[c.common] = all
	k := &known{checkout: c, source: source.root}
	if t.known[c.root] = k; t.started {
		k.record(ctx)
	}
	return c, nil
}

func mustFind(ctx context.Context, dir string) (*checkout, error) {
	c, err := findCheckout(ctx, dir)
	if err == nil && c == nil {
		err = fmt.Errorf("%s is not in a Git checkout", dir)
	}
	return c, err
}

// ownHooks reports whether config says where c's hooks are.
func (c *checkout) ownHooks() bool { return c.hooks != filepath.Join(c.common, "hooks") }
