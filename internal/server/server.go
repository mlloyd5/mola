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
	"github.com/mlloyd5/mola/internal/trigger"
)

type Server struct {
	Engine *engine.Engine
	Log    *slog.Logger
}

// PollOnce polls fl's trigger once and runs every new event, in order.
func (s *Server) PollOnce(ctx context.Context, fl *config.Flow, p trigger.Poller) ([]*store.Run, error) {
	st := s.Engine.Store
	cursor, err := st.Cursor(ctx, fl.Name)
	if err != nil {
		return nil, err
	}
	evs, next, err := p.Poll(ctx, cursor)
	if err != nil {
		return nil, err
	}
	// Mark events seen and advance the cursor before running, so a crash or a
	// long run never fires the same event twice.
	var fresh = evs[:0]
	for _, ev := range evs {
		isNew, err := st.MarkSeen(ctx, fl.Name, ev.ID)
		if err != nil {
			return nil, err
		}
		if isNew {
			fresh = append(fresh, ev)
		}
	}
	if next != cursor {
		if err := st.SetCursor(ctx, fl.Name, next); err != nil {
			return nil, err
		}
	}
	var runs []*store.Run
	for _, ev := range fresh {
		r, err := s.Engine.Run(ctx, fl, ev)
		if err != nil {
			return runs, err
		}
		runs = append(runs, r)
	}
	return runs, nil
}

// Serve polls all triggered flows until ctx is cancelled. Each flow runs its
// events sequentially; different flows run in parallel.
func (s *Server) Serve(ctx context.Context) error {
	proj := s.Engine.Project
	var wg sync.WaitGroup
	n := 0
	for _, fl := range proj.Flows {
		p, err := trigger.New(fl.Trigger, proj.Dir, proj.Settings.PollInterval.D())
		if err != nil {
			return fmt.Errorf("flow %s: %w", fl.Name, err)
		}
		if p == nil {
			continue
		}
		n++
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.loop(ctx, fl, p)
		}()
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
