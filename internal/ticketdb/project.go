package ticketdb

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sync"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/ticket"
)

// Path is where p's native tickets live.
func Path(p *config.Project) string { return filepath.Join(p.Settings.StateDir, "tickets.db") }

// OptionsFor are the store settings from p's mola.yaml.
func OptionsFor(p *config.Project) Options {
	return Options{Prefix: p.Tickets.Prefix, ApproveLabel: p.Tickets.ApproveLabel, Secrets: p.Secrets()}
}

// SourceFor returns the source tickets.source names for p. It lives here
// rather than in internal/ticket because this package imports that one. The
// native source never creates tickets.db: until mola ticket new does, it
// reads as no tickets. The caller closes it after its last use.
func SourceFor(p *config.Project) (ticket.Source, error) {
	switch p.Tickets.Source {
	case config.SourceBeads:
		return ticket.Beads{Dir: p.Dir}, nil
	case config.SourceNative:
		return &lazy{path: Path(p), o: OptionsFor(p)}, nil
	}
	return nil, fmt.Errorf("unknown tickets.source %q", p.Tickets.Source)
}

// lazy opens the store on first use once the file exists, so a long-running
// serve sees the first ticket created after it started.
type lazy struct {
	path string
	o    Options

	mu  sync.Mutex
	src ticket.Source // nil until the file exists
}

// open returns the store's source, or nil while there is no file.
func (l *lazy) open() (ticket.Source, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.src != nil {
		return l.src, nil
	}
	s, err := OpenExisting(l.path, l.o)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	l.src = s.Source()
	return l.src, nil
}

// errNoStore is what a write or a lookup finds before the first ticket.
func (l *lazy) errNoStore() error { return fmt.Errorf("no tickets yet (%s does not exist)", l.path) }

func (l *lazy) List(ctx context.Context, statuses ...string) ([]ticket.Ticket, error) {
	src, err := l.open()
	if src == nil {
		return nil, err
	}
	return src.List(ctx, statuses...)
}

func (l *lazy) Ready(ctx context.Context) ([]ticket.Ticket, error) {
	src, err := l.open()
	if src == nil {
		return nil, err
	}
	return src.Ready(ctx)
}

func (l *lazy) Show(ctx context.Context, id string) (ticket.Ticket, error) {
	src, err := l.must()
	if err != nil {
		return ticket.Ticket{}, err
	}
	return src.Show(ctx, id)
}

func (l *lazy) AddLabel(ctx context.Context, id, label string, g ticket.Guard) error {
	src, err := l.must()
	if err != nil {
		return err
	}
	return src.AddLabel(ctx, id, label, g)
}

func (l *lazy) RemoveLabel(ctx context.Context, id, label string, g ticket.Guard) error {
	src, err := l.must()
	if err != nil {
		return err
	}
	return src.RemoveLabel(ctx, id, label, g)
}

func (l *lazy) Update(ctx context.Context, id string, g ticket.Guard, c ticket.Change) error {
	src, err := l.must()
	if err != nil {
		return err
	}
	return src.Update(ctx, id, g, c)
}

// must is the source for a call about one ticket, which can't exist without
// the file.
func (l *lazy) must() (ticket.Source, error) {
	src, err := l.open()
	if err == nil && src == nil {
		err = l.errNoStore()
	}
	return src, err
}

func (*lazy) EventID(t ticket.Ticket) string { return source{}.EventID(t) }

func (*lazy) GuardsLabels() bool { return true }

func (l *lazy) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.src == nil {
		return nil
	}
	return l.src.Close()
}
