package ticketdb

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/ticket"
)

// Path is where p's native tickets live.
func Path(p *config.Project) string { return filepath.Join(p.Settings.StateDir, "tickets.db") }

// OptionsFor are the store settings from p's mola.yaml. The store decides
// routes with no council verdicts and can't tell the council's runs from
// others; for a run's writes, set Decide to Decider(p, verdicts), and Council.
func OptionsFor(p *config.Project) Options {
	return Options{Prefix: p.Tickets.Prefix, ApproveLabel: p.Tickets.ApproveLabel, Secrets: p.Secrets(), Decide: Decider(p, nil)}
}

// Decider applies p's routes for Options.Decide, with the council's verdicts
// if there are any to read.
func Decider(p *config.Project, verdicts ticket.Verdicts) func(context.Context, ticket.Ticket) (ticket.Decision, error) {
	return func(ctx context.Context, t ticket.Ticket) (ticket.Decision, error) {
		ts := []ticket.Ticket{t}
		if err := ticket.Judge(ctx, p, verdicts, ts); err != nil {
			return ticket.Decision{}, err
		}
		return ticket.Decide(p, ts[0], true), nil
	}
}

// SourceFor returns p's ticket source. It lives here rather than in
// internal/ticket because this package imports that one. It never creates
// tickets.db: until mola ticket new or import does, it reads as no tickets.
// It refuses a project whose tickets may still be in Beads (CheckMoved). The
// caller closes it after its last use.
func SourceFor(p *config.Project) (ticket.Source, error) {
	if err := CheckMoved(p); err != nil {
		return nil, err
	}
	return &lazy{path: Path(p), o: OptionsFor(p)}, nil
}

// CheckMoved refuses to read a project whose tickets may still be in Beads:
// it has a mola.yaml with no tickets.source setting, a .beads directory, and
// no tickets.db with a ticket in it. Until Mola dropped its Beads adapter,
// such a project's tickets were read with bd; reading it now would show an
// empty board and start nothing, as if the backlog were gone. Running mola
// ticket import -from-beads fills tickets.db, and setting tickets.source:
// native says to start without them. An empty tickets.db doesn't count,
// since an import that failed part way may leave one. A directory without
// mola.yaml isn't a Mola project to fix, so it is never refused.
func CheckMoved(p *config.Project) error {
	if p.Tickets.Source != "" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(p.Dir, "mola.yaml")); err != nil {
		return nil
	}
	beads := beadsDir(p.Dir)
	if beads == "" {
		return nil
	}
	if has, err := hasTickets(p); err != nil || has {
		return err
	}
	return fmt.Errorf("found Beads tickets in %s but none in %s: Mola no longer reads Beads. "+
		"Run mola ticket import -from-beads to move them, or set tickets: {source: native} in mola.yaml to start without them", beads, Path(p))
}

// beadsDir is the .beads directory bd would use for dir, looking in dir and
// its parents up to the top of its Git checkout, or "" if there is none.
// Outside a checkout only dir itself is checked, so a stray ~/.beads can't
// refuse unrelated projects.
func beadsDir(dir string) string {
	var dirs []string
	for d := dir; ; d = filepath.Dir(d) {
		dirs = append(dirs, d)
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			break
		}
		if filepath.Dir(d) == d {
			dirs = dirs[:1]
			break
		}
	}
	for _, d := range dirs {
		if fi, err := os.Stat(filepath.Join(d, ".beads")); err == nil && fi.IsDir() {
			return filepath.Join(d, ".beads")
		}
	}
	return ""
}

// hasTickets reports whether p has a store with a ticket in it. The
// dashboard asks on every refresh, so it doesn't read them all.
func hasTickets(p *config.Project) (bool, error) {
	s, err := OpenExisting(Path(p), OptionsFor(p))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer s.Close()
	return notEmpty(context.Background(), s.db)
}

func notEmpty(ctx context.Context, q querier) (has bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tickets)`).Scan(&has)
	return has, err
}

// lazy opens the store on first use once the file exists, so a long-running
// serve sees the first ticket created after it started. It keeps one handle
// but checks the path on each use, so a tickets.db that was deleted or
// replaced (a restore, rm -rf .mola) is read afresh rather than through the
// unlinked file.
type lazy struct {
	path string
	o    Options

	mu     sync.Mutex
	src    ticket.Source // nil until the file exists
	file   os.FileInfo   // what path was when src was opened
	closed bool
}

// errClosed is what a call after Close finds.
var errClosed = errors.New("ticket source is closed")

// open returns the store's source, or nil while there is no file.
func (l *lazy) open() (ticket.Source, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, errClosed
	}
	// Stat before opening: if the file is replaced in between, the next call
	// sees a different file and opens again, rather than keeping the new
	// identity with the old handle. The open handle keeps the old inode from
	// being reused, so SameFile can't mistake a new file for it. A call still
	// using the old handle when it closes fails once, as any read can.
	fi, err := os.Stat(l.path)
	if l.src != nil {
		if err == nil && os.SameFile(fi, l.file) {
			return l.src, nil
		}
		l.src.Close()
		l.src, l.file = nil, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s, err := OpenExisting(l.path, l.o)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	l.src, l.file = s.Source(), fi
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

func (l *lazy) Approve(ctx context.Context, id, flow string, g ticket.Guard) error {
	src, err := l.must()
	if err != nil {
		return err
	}
	return src.Approve(ctx, id, flow, g)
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

func (l *lazy) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	if l.src == nil {
		return nil
	}
	src := l.src
	l.src = nil
	return src.Close()
}
