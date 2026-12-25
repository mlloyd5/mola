package workspace

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"sync"
)

// Trust knows, for one run, which filters its repositories had before the first
// agent with limits started, so also what a before hook set up. What comes or
// changes later can be an agent's. From then on, Mola makes worktrees without
// Git hooks and with only these filters. The zero value is ready to use.
type Trust struct {
	mu      sync.Mutex
	started bool // an agent with limits has
	trusted trusted
}

// trusted has all filters that a repository had, by the Git directory that its
// worktrees share, and those that were in effect in a checkout, by its top.
// Contexts share it, so it never changes.
type trusted map[string]filters

// ours is before the top of a worktree that Mola made, in trusted. A before hook
// of its step may still set up the filters there, so another known one is fine.
const ours = "worktree of Mola: "

// hold reports whether path is in one of these repositories.
func (t trusted) hold(path string) bool {
	for dir := range t {
		if below(dir, path) || filepath.Base(dir) == ".git" && below(filepath.Dir(dir), path) {
			return true
		}
	}
	return false
}

// Begin is for just before an agent starts, after the hooks before it. The
// context that it returns is for all that looks at the workspace because of that
// agent. For the first agent with limits, dirs has to have what later steps use
// as well.
func (t *Trust) Begin(ctx context.Context, limited bool, dirs ...string) context.Context {
	if !t.limited() {
		var repos []*checkout
		for _, dir := range unique(dirs) {
			if c, err := findCheckout(ctx, dir); err == nil {
				repos = append(repos, c)
			}
		}
		t.learn(ctx, repos...) // whoever looks at one that Git can't read notices
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.started = t.started || limited
	return context.WithValue(ctx, trustedKey{}, t.trusted)
}

// learn adds the filters that repos have now. Once an agent with limits has
// started, that is only what is in effect in a checkout that is new.
func (t *Trust) learn(ctx context.Context, repos ...*checkout) error {
	return t.learnWith(ctx, nil, repos...)
}

// learnWith is learn, and also for made, a worktree that Mola has just made.
func (t *Trust) learnWith(ctx context.Context, made *checkout, repos ...*checkout) error {
	if made != nil {
		repos = append(repos, made)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	// The owner's config can include a file from any of them.
	known := trusted{}
	for _, c := range repos {
		if c != nil {
			known[c.root], known[c.common] = nil, nil
		}
	}
	maps.Copy(known, t.trusted)
	ctx = context.WithValue(ctx, trustedKey{}, known)
	var errs []error
	for _, c := range repos {
		if c == nil || t.started && t.trusted[c.root] != nil {
			continue
		}
		now, err := c.filters(ctx)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		all := trusted{}
		maps.Copy(all, t.trusted)
		all[c.root] = now.here
		if c == made {
			all[ours+c.root] = filters{}
		}
		if !t.started {
			for key, values := range all[c.common] {
				now.own[key] = unique(slices.Concat(values, now.own[key]))
			}
			all[c.common] = now.own
		}
		t.trusted = all
	}
	return errors.Join(errs...)
}

func (t *Trust) limited() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.started
}

func (t *Trust) of(common string) filters {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.trusted[common]
}
