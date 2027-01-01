package main

import (
	"cmp"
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
	"github.com/mlloyd5/mola/internal/plan"
	"github.com/mlloyd5/mola/internal/server"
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

	files map[string]planFile // plans as last read, by name
	signs map[string]signs    // what finished runs left to notice, by run
}

// planFile is a plan as it was checked, and the file it was read from.
type planFile struct {
	info     os.FileInfo
	plan     *plan.Plan
	problems []plan.Problem
}

// loadPlan is plan.Load, but checks a file again only after it has changed:
// the dashboard asks every second.
func (s *site) loadPlan(p *config.Project, name string) (*plan.Plan, []plan.Problem, error) {
	// Before reading, so that a change in between is seen the next time.
	info, err := os.Stat(filepath.Join(p.Dir, filepath.FromSlash(plan.Rel(name))))
	if err != nil {
		return plan.Load(p, name) // which says why
	}
	s.mu.Lock()
	f, ok := s.files[name]
	s.mu.Unlock()
	if ok && os.SameFile(f.info, info) && f.info.Size() == info.Size() && f.info.ModTime().Equal(info.ModTime()) {
		return f.plan, f.problems, nil
	}
	pl, ps, err := plan.Load(p, name)
	if err == nil {
		s.mu.Lock()
		if s.files == nil {
			s.files = map[string]planFile{}
		}
		s.files[name] = planFile{info, pl, ps}
		s.mu.Unlock()
	}
	return pl, ps, err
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
	if temp && s.eng != nil && s.err == nil {
		return
	}
	// After a failure the engine still has the project as it was before.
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

// board is one reading of every project's tickets, never modified. Tickets
// are a local query, read again on each refresh.
type board struct {
	at    time.Time
	sites map[*site]siteWork
}

type siteWork struct {
	rows     []routeRow
	noRoutes bool
	at       time.Time // taken before reading, so a later one saw more
	err      error
	plans    []*planned
	planErr  error                     // why there are none
	active   map[string]store.Activity // unfinished runs, by ID
}

// merge is b with v's reading of each project that v read later. Readings can
// overlap, a decision's with the refresh's, and arrive in any order; keeping
// whichever arrived last could drop the decision's result.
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

// oldest is when the oldest rows shown were read.
func (b *board) oldest() time.Time {
	at := b.at
	for _, w := range b.sites {
		if !w.noRoutes && w.at.Before(at) {
			at = w.at
		}
	}
	return at
}

// loadBoard reads every project's tickets.
func loadBoard(ctx context.Context, sites []*site) *board {
	b := &board{sites: map[*site]siteWork{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, s := range sites {
		wg.Go(func() {
			s.refresh()
			eng, err := s.engine()
			if err != nil {
				return // reported from the site itself
			}
			w := s.readWork(ctx, eng)
			mu.Lock()
			b.sites[s] = w
			mu.Unlock()
		})
	}
	wg.Wait()
	b.at = time.Now()
	return b
}

// readWork reads the project's plans and tickets. The plans come first: a
// ticket of theirs that the second reading lacks was closed in between.
func (s *site) readWork(ctx context.Context, eng *engine.Engine) siteWork {
	w := siteWork{noRoutes: len(eng.Project.Routes) == 0, at: time.Now()}
	o := operator{p: eng.Project}
	w.plans, w.planErr = o.readPlans(ctx, func(name string) (*plan.Plan, []plan.Problem, error) { return s.loadPlan(eng.Project, name) })
	applied := slices.ContainsFunc(w.plans, func(pd *planned) bool { return pd.tickets.Epic != nil })
	if w.noRoutes && !applied {
		return w
	}
	rows, err := workRows(ctx, eng)
	if err == nil {
		err = s.addEnds(ctx, eng.Store, rows)
	}
	if !w.noRoutes {
		w.rows, w.err = rows, err
	}
	if active, err := eng.Store.Active(ctx); err == nil { // only for time, cost and s
		w.active = map[string]store.Activity{}
		for _, a := range active {
			w.active[a.RunID] = a
		}
	}
	for i, r := range rows {
		rows[i].stopping = r.run != nil && w.active[r.run.ID].State == store.Stopping
	}
	for _, pd := range w.plans {
		for i := range rows {
			if key, ours := pd.keys[rows[i].Ticket]; ours {
				rows[i].blocked = pd.blocked[key]
			}
		}
	}
	work := byTicket(rows)
	runs, ranErr := planRuns(ctx, eng.Store, w.plans)
	for _, pd := range w.plans {
		pd.work, pd.runs = work, runs
		if pd.err == nil {
			pd.err = cmp.Or(err, ranErr)
		}
		for key, m := range pd.tickets.Tasks {
			if pd.err == nil {
				pd.checks[key], pd.err = checkResult(ctx, eng.Store, m.Labels, runs[m.ID], work[m.ID])
			}
		}
	}
	return w
}

// planRuns are the runs of every plan's tickets, by ticket.
func planRuns(ctx context.Context, st *store.Store, plans []*planned) (map[string][]store.Run, error) {
	var ids []string
	for _, pd := range plans {
		for _, m := range pd.tickets.Tasks {
			ids = append(ids, m.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return st.TicketRuns(ctx, ids)
}

// addEnds notes in a few words how each finished run ended.
func (s *site) addEnds(ctx context.Context, st *store.Store, rows []routeRow) error {
	for i, r := range rows {
		if r.run == nil {
			continue
		}
		var err error
		if rows[i].after, err = st.Acceptance(ctx, r.run.ID); err != nil {
			return err
		}
		if !finished(r) {
			continue
		}
		seen, err := s.signsOf(ctx, st, r.run)
		if err != nil {
			return err
		}
		rows[i].ended, rows[i].accepted = ending(r.run, seen), seen.accept
	}
	return nil
}

// workRows is the dry run plus tickets in progress and the runs behind them.
func workRows(ctx context.Context, eng *engine.Engine) ([]routeRow, error) {
	rows, err := ticketRows(ctx, eng.Project, server.Verdicts(eng.Store), workStatuses...)
	if err != nil {
		return nil, err
	}
	if err := addDeliveries(ctx, eng.Store, rows); err != nil {
		return nil, err
	}
	addRuns(ctx, eng.Store, rows)
	if err := addLost(ctx, eng.Store, rows); err != nil {
		return nil, err
	}
	addRefused(ctx, eng.Project, eng.Store, rows)
	slices.SortStableFunc(rows, func(a, b routeRow) int {
		return slices.Index(workStates, a.state()) - slices.Index(workStates, b.state())
	})
	return rows, addFiled(ctx, eng.Project, rows)
}

// workStatuses are the statuses the Work screen lists: all but closed. A
// deferred ticket is listed as waiting.
var workStatuses = []string{ticketdb.StatusOpen, ticketdb.StatusInProgress, ticketdb.StatusDeferred}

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
// one has claimed, so the operator can close them as listed.
func addFiled(ctx context.Context, p *config.Project, rows []routeRow) error {
	if !slices.ContainsFunc(rows, finished) {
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
	workCut        = "interrupted" // its run lost its worker
	workReview     = "review"      // a run finished; judge its result
	workFailed     = "failed"      // a run failed and the ticket is still held
	workRunning    = "running"     // a run is in progress
	workQueued     = "queued"      // in the flow's inbox
	workRouted     = "routed"      // the flow will pick it up
	workSpent      = "at limit"    // the flow has run it as often as it may
	workUnrouted   = "unrouted"
	workTriaging   = "triaging" // the council is to judge it first
	workUnapproved = "unapproved"
	workInProgress = "in progress" // someone else has it
	workWaiting    = "waiting"
)

var workStates = []string{workCut, workReview, workFailed, workRunning, workQueued, workRouted, workSpent, workUnrouted, workTriaging, workUnapproved, workInProgress, workWaiting}

func (r routeRow) state() string {
	switch {
	case r.run != nil && r.giveUp != "":
		return workCut
	case r.run != nil && r.run.Status == store.StatusRunning:
		return workRunning
	case r.run != nil && r.run.Status == store.StatusSucceeded:
		return workReview
	case r.run != nil:
		return workFailed
	case r.t.Status == "in_progress":
		return workInProgress
	case r.refused != "":
		return workSpent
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
	case ticket.Triaging:
		return workTriaging
	}
	return workWaiting
}

// word is the state as a list shows it.
func (r routeRow) word() string {
	if r.stopping && r.state() == workRunning {
		return store.Stopping
	}
	return r.state()
}

// flow is where the ticket is, or would go.
func (r routeRow) flow() string {
	if r.run != nil {
		return r.run.Flow
	}
	return r.Decision.Flow
}

// to names the ticket's flow for a list, or is "".
func (r routeRow) to() string {
	if f := r.flow(); f != "" {
		return "→ " + f
	}
	return ""
}

// spent is the time and cost of r's run, or "".
func (w siteWork) spent(r routeRow, at time.Time) string {
	if r.run == nil {
		return ""
	}
	cost := r.run.CostUSD
	if a, ok := w.active[r.run.ID]; ok {
		cost = a.CostUSD
	}
	return spent(clock(took(r.run, at)), cost, r.run.CostKnown)
}

// took is how long a run took, or has taken by at if it hasn't finished.
func took(r *store.Run, at time.Time) time.Duration {
	if r.FinishedAt != nil {
		at = *r.FinishedAt
	}
	return at.Sub(r.StartedAt)
}

// finished says that r's run succeeded, and what is notable about it all the
// same: a review can have findings, or say nothing because it is incomplete.
func (r routeRow) finished() string {
	return "run " + r.run.ID + " finished" + r.inBrackets()
}

// inBrackets is what is notable about how r's run ended, such as " (1 finding)".
func (r routeRow) inBrackets() string {
	if len(r.ended) == 0 {
		return ""
	}
	return " (" + strings.Join(r.ended, ", ") + ")"
}

// reason explains the state in one line.
func (r routeRow) reason() string {
	switch r.state() {
	case workCut:
		return "run " + r.run.ID + " lost its worker; make sure that it stopped and check what it did"
	case workReview:
		if r.accepted != "" {
			return "run " + r.run.ID + " finished; " + r.accepted
		}
		return r.finished() + "; check its work"
	case workFailed:
		return whyEnded(r.run)
	case workRunning:
		if r.stopping {
			return "run " + r.run.ID + " was asked to stop, and does within " + store.HeartbeatInterval.String()
		}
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
