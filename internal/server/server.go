// Package server polls every triggered flow and runs new events.
package server

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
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
	st := s.Engine.Store
	// Drain saved work even if today's trigger is unavailable.
	var runs []*store.Run
	drain := func() error {
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			claim, err := st.Claim(ctx, fl.Name)
			if err != nil || claim == nil {
				return err
			}
			if c, ok := p.(trigger.Checker); ok {
				current, why, err := c.Current(ctx, claim.Event)
				if err != nil || !current {
					// Nothing has started, so give the delivery back. Use a
					// live context: shutdown must not burn a claim attempt.
					if rerr := st.Release(context.WithoutCancel(ctx), claim, err == nil); rerr != nil {
						return rerr
					}
					if err != nil {
						return err
					}
					s.Log.Info("dropped queued event", "flow", fl.Name, "event", claim.Event.ID, "why", why)
					continue
				}
			}
			r, err := s.Engine.RunClaim(ctx, fl, claim)
			if err != nil {
				return err
			}
			runs = append(runs, r)
		}
	}
	if err := drain(); err != nil {
		return runs, err
	}
	cursor, err := st.Cursor(ctx, fl.Name)
	if err != nil {
		return runs, err
	}
	evs, next, err := p.Poll(ctx, cursor)
	if err != nil {
		return runs, err
	}
	if err = st.Enqueue(ctx, fl.Name, cursor, next, evs); err != nil {
		return runs, err
	}
	err = drain()
	return runs, err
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
	log.Info("watching", "trigger", fl.Trigger.Type, "every", p.Interval())
	t := time.NewTicker(p.Interval())
	defer t.Stop()
	for {
		if _, err := s.PollOnce(ctx, fl, p); err != nil && ctx.Err() == nil {
			log.Error("poll failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
