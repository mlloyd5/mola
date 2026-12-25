package workspace

import (
	"context"
	"fmt"
	"maps"
	"sync"
)

// Trust says, for one run, which filters Git may run in its repositories: those
// that were in their config just before the first agent started, so also what a
// before hook set up. For a repository that comes in later, it is when that is.
// The zero value is ready to use, and nil knows nothing.
type Trust struct {
	mu      sync.Mutex
	started bool               // an agent has
	filters map[string]filters // by the Git directory that all worktrees share
	broken  []broken
}

// broken is a checkout in which a call changed what Git goes by.
type broken struct {
	*checkout
	how string
}

type runKey struct{}

// Begin is for just before an agent starts, after the hooks before it. The
// context that it returns is for all that looks at dirs because of that agent.
// Whoever does that notices if Git can't: such a directory has no filters.
func (t *Trust) Begin(ctx context.Context, dirs ...string) context.Context {
	var repos []*checkout
	for _, dir := range dirs {
		if c, err := findCheckout(ctx, dir); err == nil && c != nil {
			repos = append(repos, c)
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.look(ctx, repos...)
	t.started = true
	all := filters{}
	for _, c := range repos {
		maps.Copy(all, t.filters[c.common])
	}
	return context.WithValue(context.WithValue(ctx, trustedKey{}, all), runKey{}, t)
}

// brokenBy says how a call broke c, or nothing. The call can have led Git to a
// repository that is new here, at the top of the same checkout or below it.
func (t *Trust) brokenBy(c *checkout) string {
	_, known := t.filters[c.common]
	for _, b := range t.broken {
		if b.common == c.common || !known && below(b.root, c.root) {
			return b.how
		}
	}
	return ""
}

// look records the filters of repos as they are now, unless an agent may have
// changed them.
func (t *Trust) look(ctx context.Context, repos ...*checkout) {
	found := map[string]filters{}
	for _, c := range repos {
		if _, known := t.filters[c.common]; known && t.started || t.brokenBy(c) != "" {
			continue
		}
		if found[c.common] == nil {
			found[c.common] = filters{}
		}
		if own, _, err := readFilters(ctx, c.root); err == nil {
			maps.Copy(found[c.common], own) // a worktree can have config of its own
		}
	}
	if t.filters == nil {
		t.filters = map[string]filters{}
	}
	maps.Copy(t.filters, found)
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

// admit records a checkout that a worktree is about to be made of, or that is
// one. It returns a BrokenError if a call broke its repository.
func (t *Trust) admit(ctx context.Context, root string) (*checkout, error) {
	c, err := findCheckout(ctx, root)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, fmt.Errorf("%s is not in a Git checkout", root)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if how := t.brokenBy(c); how != "" {
		return nil, &BrokenError{root, how}
	}
	t.look(ctx, c)
	return c, nil
}
