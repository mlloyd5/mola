package workspace

import (
	"context"
	"maps"
	"sync"
)

// Trust knows, for one run, which filters its repositories had before the first
// agent with limits started, so also what a before hook set up. What comes or
// changes later can be an agent's. From then on, Mola makes worktrees without
// Git hooks and with only these filters. The zero value is ready to use.
type Trust struct {
	mu      sync.Mutex
	started bool               // an agent with limits has
	filters map[string]filters // by the Git directory that all worktrees share
}

// Begin is for just before an agent starts, after the hooks before it. The
// context that it returns is for all that looks at the workspace because of that
// agent. For the first agent with limits, dirs has to have what later steps use
// as well.
func (t *Trust) Begin(ctx context.Context, limited bool, dirs ...string) context.Context {
	if !t.limited() {
		var repos []*checkout
		for _, dir := range unique(dirs) {
			if c, err := findCheckout(ctx, dir); err == nil && c != nil {
				repos = append(repos, c)
			}
		}
		t.learn(ctx, repos...)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.started = t.started || limited
	return context.WithValue(ctx, trustedKey{}, maps.Clone(t.filters))
}

// learn adds the filters that repos have now, unless it is too late for that.
// If Git can't read the config of one, whoever looks there notices.
func (t *Trust) learn(ctx context.Context, repos ...*checkout) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.started {
		return
	}
	if t.filters == nil {
		t.filters = map[string]filters{}
	}
	for _, c := range repos {
		own, _, err := c.filters(ctx)
		if err != nil {
			continue
		}
		all := filters{} // contexts have the old map
		maps.Copy(all, t.filters[c.common])
		maps.Copy(all, own)
		t.filters[c.common] = all
	}
}

func (t *Trust) limited() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.started
}

func (t *Trust) of(common string) filters {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.filters[common]
}
