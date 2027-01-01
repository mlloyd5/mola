package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"sync"

	"github.com/mlloyd5/mola/internal/config"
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

// Settler closes the tickets of accepted work, or moves them to their next
// stage, once the project's checkout has it. See engine.Settler.
type Settler struct {
	Project *config.Project
	Store   *store.Store
	Log     *slog.Logger

	mu sync.Mutex // the flows of one serve come here at the same time
}

// errWould stops Accept just before it changes a ticket.
var errWould = errors.New("it would change the ticket")

// Accepted lists the tickets with accepted work that the owner's settings let
// Mola close or move on, once the project's checkout has the commit.
func Accepted(ctx context.Context, p *config.Project, st *store.Store) ([]string, error) {
	s := &Settler{Project: p, Store: st}
	if st == nil || s.allowed() != nil {
		return nil, nil
	}
	pending, err := st.PendingAcceptances(ctx)
	if err != nil || len(pending) == 0 {
		return nil, err
	}
	db, err := openTickets(p, st)
	if err != nil || db == nil {
		return nil, err
	}
	defer db.Close()
	var ids []string
	for _, a := range pending {
		_, err := s.accept(ctx, db, a, func() error { return errWould })
		var left *ticketdb.LeftError
		switch {
		case errors.Is(err, errWould):
			ids = append(ids, a.Ticket)
		case err != nil && !errors.As(err, &left):
			return nil, err
		}
	}
	return ids, nil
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
	if s.allowed() != nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	pending, err := s.Store.PendingAcceptances(ctx)
	if err != nil || len(pending) == 0 {
		return err
	}
	head, err := workspace.Head(ctx, s.Project.Dir)
	if err != nil || head == "" {
		return err
	}
	db, err := openTickets(s.Project, s.Store)
	if err != nil || db == nil {
		return err
	}
	defer db.Close()
	var errs []error
	for _, a := range pending {
		// Tickets that wait for this one start from the project's checkout.
		there, err := workspace.Contains(ctx, s.Project.Dir, head, a.Commit)
		if err == nil && there {
			err = s.settle(ctx, db, a)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("accepted work of run %s: %w", a.RunID, err))
		}
	}
	return errors.Join(errs...)
}

// accept closes the ticket or moves it on, if allowed gives no error.
func (s *Settler) accept(ctx context.Context, db *ticketdb.Store, a store.Acceptance, allowed func() error) (stage string, err error) {
	run, err := s.Store.LookupRun(ctx, a.RunID)
	if err != nil {
		return "", err
	}
	return db.Accept(ctx, a.Ticket, ticketdb.Accepted{Run: a.RunID, Commit: a.Commit, Reviewed: a.Reviewed, Allowed: allowed,
		Next: func(t ticket.Ticket) (from, to string, err error) {
			from, to, did, err := ticket.NextStage(s.Project, t, run.Flow)
			if err == nil && from == "" && did == "" {
				// In the first stage, the same flow could do all of it again.
				err = fmt.Errorf("it has no stage label, so Mola can't tell which stage is done: close it if all of it is, or move it on with mola advance %s", t.ID)
			}
			return from, to, err
		}})
}

// settle is for work that the project's checkout has.
func (s *Settler) settle(ctx context.Context, db *ticketdb.Store, a store.Acceptance) error {
	stage, err := s.accept(ctx, db, a, s.allowed)
	var left *ticketdb.LeftError
	switch {
	case errors.Is(err, errNotAllowed):
		return nil
	case errors.As(err, &left):
		did, err := s.Store.SettleAcceptance(ctx, a.RunID, store.AcceptanceLeft, left.Why)
		if did {
			s.Log.Info("accepted work is left to you", "ticket", a.Ticket, "run", a.RunID, "why", left.Why)
		}
		return err
	case err != nil:
		return err
	}
	// The run succeeded, but an earlier one for the ticket may not have.
	if err := s.Store.Settle(ctx, a.Ticket, a.RunID); err != nil {
		return err
	}
	did, err := s.Store.SettleAcceptance(ctx, a.RunID, store.AcceptanceDone, "")
	if did { // or another process says it
		s.Log.Info("accepted by your settings", "ticket", a.Ticket, "run", a.RunID, "stage", stage)
	}
	return err
}
