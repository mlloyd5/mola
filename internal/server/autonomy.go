package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"sync"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
	"github.com/mlloyd5/mola/internal/workspace"
)

// openTickets opens p's tickets for what the owner's settings allow. It returns
// nil if there are none yet. The caller closes it.
func openTickets(p *config.Project, st *store.Store) (*ticketdb.Store, error) {
	o := ticketdb.OptionsFor(p)
	if st != nil {
		o.Decide = ticketdb.Decider(p, Verdicts(st))
	}
	db, err := ticketdb.OpenExisting(ticketdb.Path(p), o)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return db, err
}

// Approvable lists the tickets that the owner's settings approve now. st is nil
// for a project in which nothing has run yet.
func Approvable(ctx context.Context, p *config.Project, st *store.Store) ([]ticketdb.Approval, error) {
	s, _ := p.SettingsNow()
	if !s.Autonomy.Approve.Any() {
		return nil, nil
	}
	db, err := openTickets(p, st)
	if err != nil || db == nil {
		return nil, err
	}
	defer db.Close()
	return db.Approvable(ctx, p, "", filer(st))
}

// filer finds the ticket that a run was started for, in its saved event. A run
// that was started inside another one counts as unknown: it may work on that
// one's ticket, and its event doesn't say so.
func filer(st *store.Store) ticketdb.Filer {
	return func(ctx context.Context, run string) (id string, known bool, err error) {
		if st == nil {
			return "", false, ctx.Err()
		}
		r, err := st.LookupRun(ctx, run)
		if err != nil || r.ID != run || r.Outer != "" {
			return "", false, ctx.Err()
		}
		var ev map[string]any
		if json.Unmarshal([]byte(r.Event), &ev) != nil {
			return "", false, nil
		}
		id, _ = ev[config.TicketField].(string)
		return id, true, nil
	}
}

// approve approves for fl what the owner's settings approve.
func (s *Server) approve(ctx context.Context, fl *config.Flow) error {
	p, st := s.Engine.Project, s.Engine.Store
	if now, _ := p.SettingsNow(); !now.Autonomy.Approve.Any() {
		return nil
	}
	db, err := openTickets(p, st)
	if err != nil || db == nil {
		return err
	}
	defer db.Close()
	list, err := db.Approvable(ctx, p, fl.Name, filer(st))
	if err != nil {
		return err
	}
	ids, err := db.ApproveAll(ctx, list)
	for _, id := range ids {
		s.Log.Info("approved by your settings", "flow", fl.Name, "ticket", id)
	}
	return err
}

// takeBack returns the ticket of a run that the daily cap ended, if it was the
// settings that approved it: nobody is there to do so, and it can start again
// when there is money again.
func (s *Server) takeBack(ctx context.Context, fl *config.Flow, r *store.Run, id string) error {
	if fl.Trigger.Type != config.TriggerTicket || id == "" || !r.HitDailyCap() {
		return nil
	}
	db, err := openTickets(s.Engine.Project, s.Engine.Store)
	if err != nil || db == nil {
		return err
	}
	defer db.Close()
	released, err := db.TakeBack(ctx, id, r.ID, r.EventID, fmt.Sprintf("The daily cap ended run %s. Your settings approved this ticket, so it starts again once there is room under the cap", r.ID))
	if err != nil || !released {
		return err
	}
	return s.Engine.Store.Settle(ctx, id, r.ID)
}

// Settler brings the project's checkout up to date with what runs have merged. It
// closes the tickets of accepted work, or moves them to their next stage, once
// that checkout has it. See engine.Settler.
type Settler struct {
	Project *config.Project
	Store   *store.Store
	Log     *slog.Logger

	mu sync.Mutex // the flows of one serve come here at the same time
}

// errNotAllowed is why a ticket stays pending although its work has arrived.
var errNotAllowed = errors.New("the settings no longer allow it")

func (s *Settler) allowed() error {
	if now, _ := s.Project.SettingsNow(); now.Autonomy.Close == nil || *now.Autonomy.Close != config.CloseAccepted {
		return errNotAllowed
	}
	return nil
}

func (s *Settler) Settle(ctx context.Context) error {
	now, _ := s.Project.SettingsNow()
	merges := now.Autonomy.Delivers() == config.DeliverMerge
	if s.allowed() != nil && !merges {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	pending, err := s.Store.PendingAcceptances(ctx)
	if err != nil || len(pending) == 0 {
		return err
	}
	if merges {
		err = s.update(ctx, pending)
	}
	return errors.Join(err, s.follow(ctx, pending))
}

// Behind lists the pending ones whose merge the checkout in dir doesn't have.
func Behind(ctx context.Context, dir string, pending []store.Acceptance) ([]store.Acceptance, error) {
	pending = slices.DeleteFunc(slices.Clone(pending), func(a store.Acceptance) bool { return a.Merged == "" })
	if len(pending) == 0 {
		return nil, nil
	}
	head, err := workspace.Head(ctx, dir)
	if err != nil {
		return nil, err
	}
	var out []store.Acceptance
	for _, a := range pending {
		there := false
		if head != "" {
			if there, err = workspace.Contains(ctx, dir, head, a.Merged); err != nil {
				return nil, err
			}
		}
		if !there {
			out = append(out, a)
		}
	}
	return out, nil
}

// update brings the project's checkout up to date with what runs have merged on
// origin, if nobody works with it now. The next poll tries again.
func (s *Settler) update(ctx context.Context, pending []store.Acceptance) error {
	behind, err := Behind(ctx, s.Project.Dir, pending)
	if err != nil {
		return err
	}
	var errs []error
	for _, a := range pending {
		if a.Reason != "" && !slices.Contains(behind, a) { // the owner has pulled
			errs = append(errs, s.Store.HoldAcceptance(ctx, a.RunID, ""))
		}
	}
	if len(behind) == 0 {
		return errors.Join(errs...)
	}
	alone, err := engine.WithoutRuns(s.Project.Settings.StateDir, func() error {
		for _, a := range behind {
			why, err := workspace.FastForward(ctx, s.Project.Dir, a.Base, a.Merged)
			if err != nil {
				why = err.Error()
				errs = append(errs, fmt.Errorf("update the project's checkout after run %s: %w", a.RunID, err))
			}
			if why == "" {
				s.Log.Info("updated the project's checkout", "run", a.RunID, "branch", a.Base, "commit", a.Merged)
			}
			errs = append(errs, s.Store.HoldAcceptance(ctx, a.RunID, why))
		}
		return nil
	})
	if err == nil && !alone {
		for _, a := range behind {
			errs = append(errs, s.Store.HoldAcceptance(ctx, a.RunID, "a run is going on"))
		}
	}
	return errors.Join(append(errs, err)...)
}

// follow settles those whose work the project's checkout has.
func (s *Settler) follow(ctx context.Context, pending []store.Acceptance) error {
	head, err := workspace.Head(ctx, s.Project.Dir)
	if err != nil || head == "" {
		return err
	}
	db, err := openTickets(s.Project, s.Store)
	if err != nil {
		return err
	}
	if db != nil {
		defer db.Close()
	}
	var errs []error
	for _, a := range pending {
		// Tickets that wait for this one start from the project's checkout.
		there, err := workspace.Contains(ctx, s.Project.Dir, head, a.Commit)
		switch {
		case err != nil || !there:
		case a.Ticket == "":
			err = s.Store.SettleAcceptance(ctx, a.RunID, store.AcceptanceDone, "")
		case db != nil && s.allowed() == nil:
			err = s.settle(ctx, db, a)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("accepted work of run %s: %w", a.RunID, err))
		}
	}
	return errors.Join(errs...)
}

// settle is for work that the project's checkout has.
func (s *Settler) settle(ctx context.Context, db *ticketdb.Store, a store.Acceptance) error {
	run, err := s.Store.LookupRun(ctx, a.RunID)
	if err != nil {
		return err
	}
	stage, err := db.Accept(ctx, a.Ticket, ticketdb.Accepted{Run: a.RunID, Commit: a.Commit, Reviewed: a.Reviewed, Allowed: s.allowed, Next: s.next(run.Flow)})
	var left *ticketdb.LeftError
	switch {
	case errors.Is(err, errNotAllowed):
		return nil
	case errors.As(err, &left):
		s.Log.Info("accepted work is left to you", "ticket", a.Ticket, "run", a.RunID, "why", left.Why)
		return s.Store.SettleAcceptance(ctx, a.RunID, store.AcceptanceLeft, left.Why)
	case err != nil:
		return err
	}
	s.Log.Info("accepted by your settings", "ticket", a.Ticket, "run", a.RunID, "stage", stage)
	// The run succeeded, but an earlier one for the ticket may not have.
	if err := s.Store.Settle(ctx, a.Ticket, a.RunID); err != nil {
		return err
	}
	return s.Store.SettleAcceptance(ctx, a.RunID, store.AcceptanceDone, "")
}

// next is the stage after a ticket's, once the work of a run of flow is accepted.
func (s *Settler) next(flow string) func(ticket.Ticket) (from, to string, err error) {
	return func(t ticket.Ticket) (from, to string, err error) {
		from, to, did, err := ticket.NextStage(s.Project, t, flow)
		if err == nil && from == "" && did == "" {
			// In the first stage, the same flow could do all of it again.
			err = fmt.Errorf("it has no stage label, so Mola can't tell which stage is done: close it if all of it is, or move it on with mola advance %s", t.ID)
		}
		return from, to, err
	}
}

func (s *Settler) Deliverable(ctx context.Context, run, id string) (why string, err error) {
	r, err := s.Store.LookupRun(ctx, run)
	if err != nil {
		return "", err
	}
	db, err := openTickets(s.Project, s.Store)
	if err != nil {
		return "", err
	}
	if db == nil {
		return "Mola keeps no such ticket, so it can't tell whether this was the last stage", nil
	}
	defer db.Close()
	err = db.Deliverable(ctx, id, ticketdb.Accepted{Run: run, Next: s.next(r.Flow)})
	var left *ticketdb.LeftError
	if errors.As(err, &left) {
		return left.Why, nil
	}
	return "", err
}
