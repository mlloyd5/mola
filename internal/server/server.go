// Package server polls every triggered flow and runs new events.
package server

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
	"github.com/mlloyd5/mola/internal/trigger"
)

type Server struct {
	Engine *engine.Engine
	Log    *slog.Logger
}

// PollOnce polls fl's trigger once and runs every new event, in order.
func (s *Server) PollOnce(ctx context.Context, fl *config.Flow, p trigger.Poller) ([]*store.Run, error) {
	return s.poll(ctx, fl, p, func() {})
}

// poll is PollOnce. It calls works each time it is clear that fl can run,
// which can be hours before what it runs has ended.
func (s *Server) poll(ctx context.Context, fl *config.Flow, p trigger.Poller, works func()) ([]*store.Run, error) {
	// Drain saved work even if today's trigger is unavailable.
	runs, err := s.drain(ctx, fl, p, works)
	if err != nil {
		return runs, err
	}
	if err := s.enqueue(ctx, fl, p, nil); err != nil {
		return runs, err
	}
	works()
	more, err := s.drain(ctx, fl, p, works)
	return append(runs, more...), err
}

// PollTickets is PollOnce for only these tickets: whatever else is approved or
// queued for fl stays where it is. A ticket that is queued but got no run is
// behind the delivery that Store.Working returns.
func (s *Server) PollTickets(ctx context.Context, fl *config.Flow, p *trigger.Tickets, ids []string) ([]*store.Run, error) {
	if len(ids) == 0 {
		return nil, nil // no filter would mean every ticket
	}
	if err := s.enqueue(ctx, fl, p, ids); err != nil {
		return nil, err
	}
	return s.drain(ctx, fl, p, func() {}, ids...)
}

// enqueue saves the trigger's new events, or only those for tickets.
func (s *Server) enqueue(ctx context.Context, fl *config.Flow, p trigger.Poller, tickets []string) error {
	st := s.Engine.Store
	cursor, err := st.Cursor(ctx, fl.Name)
	if err != nil {
		return err
	}
	evs, next, err := p.Poll(ctx, cursor)
	if err != nil {
		return err
	}
	if tickets != nil {
		evs = slices.DeleteFunc(evs, func(ev event.Event) bool {
			id, _ := ev.Data[config.TicketField].(string)
			return !slices.Contains(tickets, id)
		})
	}
	return st.Enqueue(ctx, fl.Name, cursor, next, evs)
}

// drain runs what is queued for fl, in order, or only the deliveries for
// tickets. It calls works before each run.
func (s *Server) drain(ctx context.Context, fl *config.Flow, p trigger.Poller, works func(), tickets ...string) (runs []*store.Run, err error) {
	st := s.Engine.Store
	for {
		if err := ctx.Err(); err != nil {
			return runs, err
		}
		claim, err := st.Claim(ctx, fl.Name, tickets...)
		if err != nil || claim == nil {
			return runs, err
		}
		current, why, err := s.prepare(ctx, p, claim)
		if err != nil || !current {
			// Nothing has started, so give the delivery back. Use a
			// live context: shutdown must not burn a claim attempt.
			if rerr := st.Release(context.WithoutCancel(ctx), claim, err == nil); rerr != nil {
				return runs, rerr
			}
			if err != nil {
				return runs, err
			}
			s.Log.Info("dropped queued event", "flow", fl.Name, "event", claim.Event.ID, "why", why)
			continue
		}
		works()
		r, err := s.Engine.RunClaim(ctx, fl, claim)
		if err != nil {
			return runs, err
		}
		runs = append(runs, r)
	}
}

// prepare asks the trigger whether claim's event should still run, and adds to
// a ticket's event the run that worked on it before.
func (s *Server) prepare(ctx context.Context, p trigger.Poller, claim *store.Claim) (current bool, why string, err error) {
	c, ok := p.(trigger.Checker)
	if !ok {
		return true, "", nil
	}
	if current, why, err = c.Current(ctx, claim.Event); err != nil || !current {
		return false, why, err
	}
	council := ""
	if c := s.Engine.Project.Tickets.Council; c != nil {
		council = c.Flow
	}
	id, _ := claim.Event.Data[config.TicketField].(string)
	claim.Event.Data["previous_run"], err = s.Engine.Store.PreviousRun(ctx, id, council)
	return err == nil, "", err
}

// Serve polls all triggered flows until ctx is cancelled. Each flow runs its
// events sequentially; different flows run in parallel.
func (s *Server) Serve(ctx context.Context) error {
	proj := s.Engine.Project
	// The ticket flows share one source, closed after they have all stopped.
	var src ticket.Source
	if trigger.NeedsTickets(proj) {
		var err error
		if src, err = ticketdb.SourceFor(proj); err != nil {
			return err
		}
		defer src.Close()
	}
	// Build every poller before starting any, so that no loop outlives an
	// early return.
	type watch struct {
		fl *config.Flow
		p  trigger.Poller
	}
	var watches []watch
	for _, fl := range proj.Flows {
		p, err := trigger.For(proj, fl, src, Verdicts(s.Engine.Store))
		if err != nil {
			return fmt.Errorf("flow %s: %w", fl.Name, err)
		}
		if p != nil {
			watches = append(watches, watch{fl, p})
		}
	}
	var wg sync.WaitGroup
	for _, w := range watches {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.loop(ctx, w.fl, w.p)
		}()
	}
	n := len(watches)
	if proj.Tickets.Council != nil {
		n++
		wg.Go(func() { s.triageLoop(ctx, src) })
	}
	s.Log.Info("serving", "flows", n)
	if n == 0 {
		s.Log.Warn("no flows with triggers; nothing to do")
	}
	wg.Wait()
	return ctx.Err()
}

func (s *Server) loop(ctx context.Context, fl *config.Flow, p trigger.Poller) {
	log := s.Log.With("flow", fl.Name)
	// The dashboard shows why a flow can't run, for those who don't read this log.
	st, live := s.Engine.Store, context.WithoutCancel(ctx)
	noted := true // an earlier serve that was killed can have left something
	note := func(err error) {
		if err == nil && !noted {
			return
		}
		noted = err != nil
		if err != nil {
			err = st.PollFailed(live, fl.Name, err.Error(), p.Interval())
		} else {
			err = st.PollWorked(live, fl.Name)
		}
		if err != nil {
			log.Warn("could not record how the poll went", "err", err)
		}
	}
	defer note(nil)
	log.Info("watching", "trigger", fl.Trigger.Type, "every", p.Interval())
	t := time.NewTicker(p.Interval())
	defer t.Stop()
	for {
		_, err := s.poll(ctx, fl, p, func() { note(nil) })
		if ctx.Err() == nil {
			if note(err); err != nil {
				log.Error("poll failed", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
