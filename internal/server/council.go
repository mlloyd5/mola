package server

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
)

// Verdicts reads the council's verdicts from the engine's store.
func (s *Server) Verdicts() ticket.Verdicts { return s.Engine.Store.Verdict }

// Triage runs the council on every open ticket that a rule holds for its
// verdict, one at a time, and returns how many it judged.
func (s *Server) Triage(ctx context.Context, src ticket.Source) (int, error) {
	p := s.Engine.Project
	if p.Tickets.Council == nil {
		return 0, nil
	}
	open, err := src.List(ctx, "open")
	if err == nil {
		err = ticket.Judge(ctx, p, s.Verdicts(), open)
	}
	if err != nil {
		return 0, err
	}
	n := 0
	for _, t := range open {
		if ticket.Decide(p, t, true).State != ticket.Triaging {
			continue
		}
		if err := ctx.Err(); err != nil {
			return n, err
		}
		if _, _, err := s.Judge(ctx, src, t); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// Judge runs the council on t's current revision and saves its verdict.
// A run that fails before voting saves an empty verdict, like a split
// council, so the ticket isn't judged again until it is edited.
func (s *Server) Judge(ctx context.Context, src ticket.Source, t ticket.Ticket) (map[string]string, *store.Run, error) {
	p := s.Engine.Project
	c := p.Tickets.Council
	if c == nil {
		return nil, nil, fmt.Errorf("no tickets.council in mola.yaml")
	}
	fl := p.Flows[c.Flow]
	t.Council = nil
	run, state, err := s.Engine.RunStep(ctx, fl, t.Event(src.EventID(t), ticket.Decision{}), c.Step)
	if err != nil {
		return nil, run, err
	}
	if ctx.Err() != nil {
		// An interrupted council hasn't judged anything.
		return nil, run, ctx.Err()
	}
	verdict := Verdict(c, fl.Step(c.Step).Parallel, state)
	if err := s.Engine.Store.SaveVerdict(context.WithoutCancel(ctx), ticket.CouncilKey(p, t), t.ID, run.ID, verdict); err != nil {
		return nil, run, err
	}
	s.Log.Info("council judged ticket", "ticket", t.ID, "run", run.ID, "status", run.Status, "verdict", verdict)
	return verdict, run, nil
}

// Verdict keeps the fields where at least quorum branches (one, without a
// quorum) agreed on one of the allowed values.
func Verdict(c *config.Council, pa *config.Parallel, st *engine.StepState) map[string]string {
	verdict := map[string]string{}
	if st == nil {
		return verdict
	}
	for f, allowed := range c.Fields {
		v, ok := st.Votes[f]
		s, isStr := v.Value.(string)
		s = strings.ToLower(strings.TrimSpace(s))
		if ok && isStr && v.Count >= max(pa.Quorum, 1) && slices.Contains(allowed, s) {
			verdict[f] = s
		}
	}
	return verdict
}

func (s *Server) triageLoop(ctx context.Context, src ticket.Source) {
	every := s.Engine.Project.Settings.PollInterval.D()
	s.Log.Info("triaging tickets", "flow", s.Engine.Project.Tickets.Council.Flow, "every", every)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if _, err := s.Triage(ctx, src); err != nil && ctx.Err() == nil {
			s.Log.Error("triage failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
