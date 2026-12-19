package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// site is one project shown on the dashboard.
type site struct {
	name, dir string

	mu   sync.Mutex
	eng  *engine.Engine
	err  error
	temp bool // no database yet: viewing a project must not create one
}

// openSites lists the current project and every project in the user's list.
// temp says the current project is shown from an in-memory store.
func openSites(current *engine.Engine, temp bool) ([]*site, error) {
	refs, err := config.Projects()
	if err != nil {
		return nil, err
	}
	var out []*site
	found := false
	for _, r := range refs {
		s := &site{name: r.Name, dir: r.Dir}
		if sameDir(r.Dir, current.Project.Dir) {
			s.eng, s.temp, found = current, temp, true
		}
		out = append(out, s)
	}
	if !found {
		out = slices.Insert(out, 0, &site{name: filepath.Base(current.Project.Dir), dir: current.Project.Dir, eng: current, temp: temp})
	}
	return out, nil
}

func sameDir(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return a == b
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

func (s *site) engine() (*engine.Engine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.eng, s.err
}

// refresh opens the project, or retries one that failed or had no database.
func (s *site) refresh() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.eng != nil && !s.temp {
		return
	}
	p, err := config.Load(s.dir)
	if err != nil {
		s.err = err
		return
	}
	path := filepath.Join(p.Settings.StateDir, "mola.db")
	_, err = os.Stat(path)
	temp := errors.Is(err, os.ErrNotExist)
	if temp && s.eng != nil {
		return
	}
	if temp {
		path = ":memory:"
	}
	db, err := store.Open(path)
	if err != nil {
		s.err = err
		return
	}
	db.Secrets = p.Secrets()
	// A temporary store may still be in use by a reader; it holds nothing and
	// is released with the process.
	s.eng, s.err, s.temp = &engine.Engine{Project: p, Store: db, Log: slog.New(slog.DiscardHandler)}, nil, temp
}

// handoff opens the database of a project shown from a temporary store once
// a run has created it. Until then it only checks for the file, so it is
// cheap enough to call on every refresh.
func (s *site) handoff() {
	s.mu.Lock()
	ready := s.temp && s.eng != nil && !noDatabase(s.eng.Project)
	s.mu.Unlock()
	if ready {
		s.refresh()
	}
}

func (s *site) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.eng != nil {
		s.eng.Store.Close()
	}
}

// board is one reading of every project's tickets, never modified. Native
// tickets are a local query, read again on each refresh. Beads is too slow to
// ask on each redraw, so a Beads project's reading is reused for boardAge.
type board struct {
	at    time.Time
	sites map[*site]siteWork
	slow  bool // asked Beads; set by the dashboard
}

type siteWork struct {
	rows     []routeRow
	noRoutes bool
	beads    bool
	at       time.Time // taken before reading, so a later one saw more
	err      error
}

const boardAge = 30 * time.Second

// merge is b with v's reading of each project that v read later. Readings can
// overlap, a decision's with the refresh's, and arrive in any order; a whole
// board kept by when it started can carry older Beads rows reused through
// fresh, and would drop the decision's result.
func (b *board) merge(v *board) *board {
	if b == nil {
		return v
	}
	out := &board{at: b.at, sites: maps.Clone(b.sites)}
	if v.at.After(out.at) {
		out.at = v.at
	}
	for s, w := range v.sites {
		if old, ok := out.sites[s]; !ok || w.at.After(old.at) {
			out.sites[s] = w
		}
	}
	return out
}

// oldest is when the oldest rows shown were read: for Beads, their age.
func (b *board) oldest() time.Time {
	at := b.at
	for _, w := range b.sites {
		if !w.noRoutes && w.at.Before(at) {
			at = w.at
		}
	}
	return at
}

// slowWith reports whether reading with b as prev will ask Beads.
func (b *board) slowWith() bool {
	if b == nil {
		return true
	}
	for s, w := range b.sites {
		if _, ok := b.fresh(s); w.beads && !ok {
			return true
		}
	}
	return false
}

// due reports whether a refresh should read tickets again.
func (b *board) due() bool {
	if time.Since(b.at) > boardAge {
		return true
	}
	for _, w := range b.sites {
		if !w.beads && !w.noRoutes {
			return true
		}
	}
	return false
}

// fresh is prev's reading of a Beads project, while it is young enough.
func (b *board) fresh(s *site) (siteWork, bool) {
	if b == nil {
		return siteWork{}, false
	}
	w, ok := b.sites[s]
	return w, ok && w.beads && time.Since(w.at) < boardAge
}

// loadBoard reads every project's tickets, reusing what prev read from Beads
// recently. A nil prev reads everything.
func loadBoard(ctx context.Context, sites []*site, prev *board) *board {
	b := &board{sites: map[*site]siteWork{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, s := range sites {
		wg.Go(func() {
			w, ok := prev.fresh(s)
			if !ok {
				s.refresh()
				eng, err := s.engine()
				if err != nil {
					return // reported from the site itself
				}
				w = siteWork{noRoutes: len(eng.Project.Routes) == 0,
					beads: eng.Project.Tickets.Source == config.SourceBeads, at: time.Now()}
				if !w.noRoutes {
					w.rows, w.err = workRows(ctx, eng)
				}
			}
			mu.Lock()
			b.sites[s] = w
			mu.Unlock()
		})
	}
	wg.Wait()
	b.at = time.Now()
	return b
}

// workRows is the dry run plus tickets in progress and the runs behind them.
func workRows(ctx context.Context, eng *engine.Engine) ([]routeRow, error) {
	rows, err := ticketRows(ctx, eng.Project, workStatuses(eng.Project)...)
	if err != nil {
		return nil, err
	}
	if err := addDeliveries(ctx, eng.Store, rows); err != nil {
		return nil, err
	}
	addRuns(ctx, eng.Store, rows)
	slices.SortStableFunc(rows, func(a, b routeRow) int {
		return slices.Index(workStates, a.state()) - slices.Index(workStates, b.state())
	})
	return rows, addFiled(ctx, eng.Project, rows)
}

// workStatuses are the statuses the Work screen lists. Natively a ticket
// deferred without a date has its own status, where Beads would say blocked.
func workStatuses(p *config.Project) []string {
	if p.Tickets.Source == config.SourceNative {
		return []string{ticketdb.StatusOpen, ticketdb.StatusInProgress, ticketdb.StatusDeferred}
	}
	return []string{"open", "in_progress", "blocked"}
}

// addRuns connects each ticket to the run that claimed or was given it.
func addRuns(ctx context.Context, st *store.Store, rows []routeRow) {
	for i := range rows {
		r := &rows[i]
		id, claimed := strings.CutPrefix(r.t.Assignee, ticket.ClaimPrefix)
		if !claimed && r.Delivery != nil {
			id = r.Delivery.RunID
		}
		if id == "" {
			continue
		}
		// The run may belong to another checkout's database.
		if run, err := st.LookupRun(ctx, id); err == nil && run.ID == id {
			r.run = run
		}
	}
}

// addFiled lists, for each finished run, the open tickets it created and no
// one has claimed, so the operator can close them as listed. Beads tickets
// don't record their creator.
func addFiled(ctx context.Context, p *config.Project, rows []routeRow) error {
	if p.Tickets.Source != config.SourceNative || !slices.ContainsFunc(rows, finished) {
		return nil
	}
	s, err := ticketdb.OpenExisting(ticketdb.Path(p), ticketdb.OptionsFor(p))
	if err != nil {
		return err // the rows came from this file
	}
	defer s.Close()
	for i := range rows {
		if finished(rows[i]) {
			if rows[i].filed, err = s.FiledBy(ctx, rows[i].run.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func finished(r routeRow) bool { return r.run != nil && r.run.FinishedAt != nil }

// States on the Work screen, in display order.
const (
	workReview     = "review"  // a run finished; judge its result
	workFailed     = "failed"  // a run failed and the ticket is still held
	workRunning    = "running" // a run is in progress
	workQueued     = "queued"  // in the flow's inbox
	workRouted     = "routed"  // the flow will pick it up
	workUnrouted   = "unrouted"
	workUnapproved = "unapproved"
	workInProgress = "in progress" // someone else has it
	workWaiting    = "waiting"
)

var workStates = []string{workReview, workFailed, workRunning, workQueued, workRouted, workUnrouted, workUnapproved, workInProgress, workWaiting}

func (r routeRow) state() string {
	switch {
	case r.run != nil && r.run.Status == store.StatusRunning:
		return workRunning
	case r.run != nil && r.run.Status == store.StatusSucceeded:
		return workReview
	case r.run != nil:
		return workFailed
	case r.t.Status == "in_progress":
		return workInProgress
	case r.Delivery != nil:
		return workQueued
	}
	switch r.Decision.State {
	case ticket.Routed:
		return workRouted
	case ticket.Unapproved:
		return workUnapproved
	case ticket.Unrouted:
		return workUnrouted
	}
	return workWaiting
}

// flow is where the ticket is, or would go.
func (r routeRow) flow() string {
	if r.run != nil {
		return r.run.Flow
	}
	return r.Decision.Flow
}

// reason explains the state in one line.
func (r routeRow) reason() string {
	switch r.state() {
	case workReview:
		return "run " + r.run.ID + " finished; check its work"
	case workFailed:
		return "run " + r.run.ID + " " + r.run.Status + ": " + r.run.Error
	case workRunning:
		return "run " + r.run.ID
	case workInProgress:
		return "assigned to " + r.t.Assignee
	}
	return r.why()
}

func age(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}
