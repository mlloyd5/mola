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

	// capped has the tickets whose council the daily cap ended, for the sweeps
	// of this process, which come one after another. A restart forgets them, as
	// it may bring a higher cap.
	capped map[string]capped
}

// PollOnce polls fl's trigger once and runs every new event, in order.
func (s *Server) PollOnce(ctx context.Context, fl *config.Flow, p trigger.Poller) ([]*store.Run, error) {
	return s.poll(ctx, fl, p, nil)
}

// poll is PollOnce. It calls works, which can be nil, each time a run of fl has
// started, which can be hours before that has ended.
func (s *Server) poll(ctx context.Context, fl *config.Flow, p trigger.Poller, works func()) ([]*store.Run, error) {
	tickets := fl.Trigger.Type == config.TriggerTicket
	if s.Engine.Settler != nil {
		// The owner may have merged accepted work since, or nobody may use the
		// project's checkout any more.
		if err := s.Engine.Settler.Settle(ctx); err != nil {
			s.Log.Warn("follow up on accepted work", "err", err)
		}
	}
	// Drain saved work even if today's trigger is unavailable.
	runs, err := s.drain(ctx, fl, p, works)
	if err != nil {
		return runs, err
	}
	// Without room today, new events stay with the trigger instead of piling up.
	if err := s.Engine.Room(ctx, fl); err != nil {
		return runs, err
	}
	if tickets {
		if err := s.approve(ctx, fl); err != nil {
			s.Log.Warn("approve what the settings approve", "flow", fl.Name, "err", err)
		}
	}
	if err := s.enqueue(ctx, fl, p, nil); err != nil {
		return runs, err
	}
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
	if err := s.Engine.Room(ctx, fl); err != nil {
		return nil, err
	}
	if err := s.enqueue(ctx, fl, p, ids); err != nil {
		return nil, err
	}
	return s.drain(ctx, fl, p, nil, ids...)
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
// tickets. It calls works when each run has started.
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
		if err == nil && current {
			err = s.Engine.Room(ctx, fl)
		}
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
		r, err := s.Engine.RunClaim(ctx, fl, claim, works)
		if err != nil {
			return runs, err
		}
		runs = append(runs, r)
		id, _ := claim.Event.Data[config.TicketField].(string)
		if err := s.takeBack(context.WithoutCancel(ctx), fl, r, id); err != nil {
			s.Log.Warn("release the ticket of a run that the daily cap ended", "ticket", id, "err", err)
		}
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

// noter records whether flow can run, for the dashboard: not everybody reads
// this log. A nil error takes back an earlier one.
func (s *Server) noter(ctx context.Context, flow string, every time.Duration) func(error) {
	st, live := s.Engine.Store, context.WithoutCancel(ctx)
	noted := true // an earlier serve that was killed can have left something
	return func(err error) {
		if err == nil && !noted {
			return
		}
		noted = err != nil
		if err != nil {
			err = st.PollFailed(live, flow, err.Error(), every)
		} else {
			err = st.PollWorked(live, flow)
		}
		if err != nil {
			s.Log.Warn("could not record how the poll went", "flow", flow, "err", err)
		}
	}
}

func (s *Server) loop(ctx context.Context, fl *config.Flow, p trigger.Poller) {
	log := s.Log.With("flow", fl.Name)
	note := s.noter(ctx, fl.Name, p.Interval())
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
