package ticketdb

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/mlloyd5/mola/internal/ticket"
)

// Source serves the store to routing, the ticket trigger and the dashboard.
// Its writes are the operator's decisions. Closing it closes the store.
func (s *Store) Source() ticket.Source { return source{s} }

type source struct{ s *Store }

func (src source) List(ctx context.Context, statuses ...string) ([]ticket.Ticket, error) {
	ts, err := src.s.List(ctx, statuses...)
	return common(ts), err
}

func (src source) Ready(ctx context.Context) ([]ticket.Ticket, error) {
	ts, err := src.s.Ready(ctx)
	return common(ts), err
}

func (src source) Show(ctx context.Context, id string) (ticket.Ticket, error) {
	t, err := src.s.Get(ctx, id)
	if err != nil {
		return ticket.Ticket{}, err
	}
	return t.Common(), nil
}

func (src source) Approve(ctx context.Context, id, flow string, g ticket.Guard) error {
	_, err := src.s.Approve(ctx, Operator, id, flow, g)
	return err
}

func (src source) RemoveLabel(ctx context.Context, id, label string, g ticket.Guard) error {
	_, err := src.s.RemoveLabel(ctx, Operator, id, label, g)
	return err
}

// Update makes the two changes Change names: Release and Complete.
func (src source) Update(ctx context.Context, id string, g ticket.Guard, c ticket.Change) error {
	var err error
	switch {
	case is(c.Status, StatusOpen) && is(c.Assignee, "") && c.Note == "":
		_, err = src.s.Release(ctx, Operator, id, g)
	case is(c.Status, StatusClosed) && c.Assignee == nil:
		_, err = src.s.CloseTicket(ctx, Operator, id, g, false, c.Note)
	default:
		err = errors.New("the native ticket store only releases or closes through Update")
	}
	return err
}

func is(p *string, v string) bool { return p != nil && *p == v }

// EventID is "<id>@<revision>": every change, labels included, moves the
// revision, so it names one version of the ticket.
func (source) EventID(t ticket.Ticket) string { return t.ID + "@" + t.Revision }

func (src source) Close() error { return src.s.Close() }

// Common is t as routing and the trigger see it, with its revision.
func (t Ticket) Common() ticket.Ticket {
	epic := ""
	if i := slices.IndexFunc(t.Links, func(l Link) bool { return l.Kind == Parent }); i >= 0 {
		epic = t.Links[i].Other
	}
	updated, _ := time.Parse(time.RFC3339Nano, t.UpdatedAt)
	return ticket.Ticket{Updated: updated, ID: t.ID, Title: t.Title, Description: t.Description, Acceptance: t.Acceptance,
		Type: t.Type, Priority: t.Priority, Labels: t.Labels, Status: t.Status, Assignee: t.Assignee,
		Revision: strconv.FormatInt(t.Revision, 10), ApprovedFlow: t.ApprovedFlow, BySettings: t.ApprovedBy == Settings.String(), Own: t.CreatedBy == Operator.String(), Epic: epic}
}

func common(ts []Ticket) []ticket.Ticket {
	if ts == nil {
		return nil
	}
	out := make([]ticket.Ticket, len(ts))
	for i, t := range ts {
		out[i] = t.Common()
	}
	return out
}
