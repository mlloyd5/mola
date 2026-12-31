package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
)

// dailyCap is the project's cap at this moment, 0 if there is none.
func (e *Engine) dailyCap() float64 {
	// Whatever is wrong with the settings, the cap stays.
	if s, _ := e.Project.SettingsNow(); s.USDPerDay != nil {
		return *s.USDPerDay
	}
	return 0
}

// reservation adds to a call what the daily cap needs to know about it.
func (e *Engine) reservation(call store.Invocation, a config.Agent) store.Invocation {
	call.Cap, call.Free = e.dailyCap(), e.Project.Free(a)
	if a.Limits.USD != nil {
		call.Limit = *a.Limits.USD
	}
	return call
}

// Room returns a store.ErrDailyCap if today's money doesn't last for another
// run of fl, before anything has started. A run needs room for its
// max_cost_usd, and in any case for all calls of its dearest step: it would only
// start to be stopped. More than the cap is never needed, or the flow would
// never start. A flow whose agents cost nothing always has room.
func (e *Engine) Room(ctx context.Context, fl *config.Flow) error {
	cap := e.dailyCap()
	if cap == 0 {
		return nil
	}
	calls, need := map[string]float64{}, 0.0
	for _, name := range e.Project.FlowAgents(fl) {
		usd, err := e.Store.Reserve(ctx, e.reservation(store.Invocation{Agent: name}, e.Project.Agents[name]))
		if err != nil {
			return err
		}
		calls[name] = usd
	}
	for _, st := range fl.Steps {
		need = max(need, e.Project.StepNeed(st, func(agent string) float64 { return calls[agent] }))
	}
	if need == 0 {
		return nil
	}
	spent, err := e.Store.Today(ctx)
	if err != nil {
		return err
	}
	if err := spent.Allow(cap, min(cap, max(need, fl.Limits.MaxCostUSD))); err != nil {
		return fmt.Errorf("%w. So no new run starts now. A running mola serve goes on after midnight; otherwise run this again then. %s", err, e.raise())
	}
	return nil
}

// raise says how to go on today.
func (e *Engine) raise() string {
	return fmt.Sprintf("To go on today, raise project_usd_per_day in %s, and restart mola serve if it is running", e.Project.CapSource())
}

// refused is what a run ends with when its call was refused.
func (e *Engine) refused(err error, rs *runState) error {
	if !errors.Is(err, store.ErrDailyCap) {
		return err
	}
	err = fmt.Errorf("%w. %s", err, e.raise())
	if id, _ := rs.ctx.Event[config.TicketField].(string); id != "" && rs.flow.Trigger.Type != config.TriggerCouncil {
		err = fmt.Errorf("%w. If the run holds the ticket, mola ticket release %s lets it start again", err, id)
	}
	return err
}
