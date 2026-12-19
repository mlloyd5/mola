package trigger

import (
	"context"
	"fmt"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/ticket"
)

// Checker is implemented by triggers whose events can stop being wanted
// between being queued and being run.
type Checker interface {
	// Current reports whether ev should still run, or why not. It may add
	// fields to ev that are only known just before the run.
	Current(ctx context.Context, ev event.Event) (ok bool, why string, err error)
}

// For builds the poller for a flow, or nil for manual triggers. A ticket flow
// reads src, which the caller opens once per project and closes after the
// poller's last use; the other flows ignore it.
func For(p *config.Project, fl *config.Flow, src ticket.Source) (Poller, error) {
	if fl.Trigger.Type != config.TriggerTicket {
		return New(fl.Trigger, p.Dir, p.Settings.PollInterval.D())
	}
	if src == nil {
		return nil, fmt.Errorf("flow %s has a ticket trigger but no ticket source", fl.Name)
	}
	every := fl.Trigger.Every.D()
	if every == 0 {
		every = p.Settings.PollInterval.D()
	}
	return &Tickets{Project: p, Source: src, Flow: fl.Name, Every: every}, nil
}

// NeedsTickets reports whether any of p's flows reads tickets.
func NeedsTickets(p *config.Project) bool {
	for _, fl := range p.Flows {
		if fl.Trigger.Type == config.TriggerTicket {
			return true
		}
	}
	return false
}

// Tickets emits the approved, ready tickets that the routes send to Flow.
// Every flow evaluates the whole route table, so one ticket has one owner.
type Tickets struct {
	Project *config.Project
	Source  ticket.Source // owned by the caller of For; shared by every ticket flow
	Flow    string
	Every   time.Duration
}

func (t *Tickets) Interval() time.Duration { return t.Every }

func (t *Tickets) Poll(ctx context.Context, cursor string) ([]event.Event, string, error) {
	ready, err := t.Source.Ready(ctx)
	if err != nil {
		return nil, cursor, err
	}
	var evs []event.Event
	for _, tk := range ready {
		if d, ok := t.mine(tk); ok {
			evs = append(evs, tk.Event(t.Source.EventID(tk), d))
		}
	}
	return evs, cursor, nil
}

func (t *Tickets) mine(tk ticket.Ticket) (ticket.Decision, bool) {
	d := ticket.Decide(t.Project, tk, true)
	return d, d.State == ticket.Routed && d.Flow == t.Flow
}

func (t *Tickets) Current(ctx context.Context, ev event.Event) (bool, string, error) {
	id, _ := ev.Data[config.TicketField].(string)
	ready, err := t.Source.Ready(ctx)
	if err != nil {
		return false, "", err
	}
	isReady := false
	for _, tk := range ready {
		isReady = isReady || tk.ID == id
	}
	if !isReady {
		return false, "no longer ready", nil
	}
	tk, err := t.Source.Show(ctx, id)
	if err != nil {
		return false, "", err
	}
	if t.Source.EventID(tk) != ev.ID {
		return false, "edited since it was queued", nil
	}
	d := ticket.Decide(t.Project, tk, true)
	switch {
	case d.State != ticket.Routed:
		return false, d.Why, nil
	case d.Flow != t.Flow:
		return false, "now routed to " + d.Flow, nil
	}
	// The run sees the labels and rule that passed this check.
	fresh := tk.Event(ev.ID, d).Data
	ev.Data["labels"], ev.Data["route"] = fresh["labels"], fresh["route"]
	// Lets the flow's claim fail if the ticket is edited from here on.
	ev.Data["revision"] = tk.Revision
	return true, "", nil
}
