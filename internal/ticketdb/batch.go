package ticketdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/ticket"
)

// Batch is several changes by one actor, written together or not at all.
// Each method keeps the rules of the Store method with its name: it moves the
// ticket's revision, records one event and scans the text it stores. An error
// from any of them ends the batch.
type Batch struct {
	s    *Store
	by   Actor
	tx   *sql.Tx
	mark map[string]any
	err  error
}

// Batch runs fn's changes in one transaction. mark is added to the data of
// every event that changes a ticket, so that a later batch can tell its own
// changes from ones made by hand. A read through the Store inside fn would
// wait for the transaction for ever: use the Batch's own.
func (s *Store) Batch(ctx context.Context, by Actor, mark map[string]any, fn func(*Batch) error) error {
	if err := operatorOnly(by, "change several"); err != nil {
		return err
	}
	return s.batch(ctx, by, mark, fn)
}

func (s *Store) batch(ctx context.Context, by Actor, mark map[string]any, fn func(*Batch) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return dbError(err)
	}
	defer tx.Rollback()
	b := &Batch{s: s, by: by, tx: tx, mark: mark}
	// A failed change may have written part of itself.
	if err := fn(b); err != nil {
		return err
	}
	if b.err != nil {
		return b.err
	}
	return tx.Commit()
}

func (b *Batch) change(ctx context.Context, id string, g ticket.Guard, kind string, text []string, fn update) error {
	if b.err == nil {
		b.err = b.tryChange(ctx, id, g, kind, text, fn)
	}
	return b.err
}

func (b *Batch) tryChange(ctx context.Context, id string, g ticket.Guard, kind string, text []string, fn update) error {
	if err := b.s.scan(text...); err != nil {
		return err
	}
	// changeIn moves the revision before it knows whether anything changes.
	if _, err := b.tx.ExecContext(ctx, "SAVEPOINT one"); err != nil {
		return err
	}
	_, err := b.s.changeIn(ctx, b.tx, id, g, b.by, kind, func(tx *sql.Tx, t *Ticket) (map[string]any, error) {
		data, err := fn(tx, t)
		if data == nil {
			data = map[string]any{}
		}
		for k, v := range b.mark {
			data[k] = v
		}
		return data, err
	})
	if errors.Is(err, errNoop) {
		_, err = b.tx.ExecContext(ctx, "ROLLBACK TO one")
	}
	if err != nil {
		return err
	}
	_, err = b.tx.ExecContext(ctx, "RELEASE one")
	return err
}

func (b *Batch) Create(ctx context.Context, n New) (Ticket, error) {
	if b.err != nil {
		return Ticket{}, b.err
	}
	t, err := b.s.prepare(b.by, n)
	if err == nil {
		t, err = b.s.create(ctx, b.tx, b.by, t, n.Blocks)
	}
	b.err = err
	return t, err
}

func (b *Batch) Edit(ctx context.Context, id string, e Edit) error {
	return b.change(ctx, id, ticket.Guard{}, "edit", e.text(), b.s.edit(e))
}

func (b *Batch) AddLabel(ctx context.Context, id, label string) error {
	if label == "" {
		b.err = errors.New("a label can't be empty")
	}
	return b.change(ctx, id, ticket.Guard{}, "label", []string{label}, b.s.label(ctx, b.by, label, b.s.flowNow))
}

func (b *Batch) RemoveLabel(ctx context.Context, id, label string) error {
	return b.change(ctx, id, ticket.Guard{}, "unlabel", nil, unlabel(label))
}

func (b *Batch) Link(ctx context.Context, id, kind, other string) error {
	if err := b.s.checkLinkKind(b.by, kind); err != nil {
		b.err = err
	} else if id == other {
		b.err = errors.New("a ticket can't link to itself")
	}
	return b.change(ctx, id, ticket.Guard{}, "link", nil, b.s.link(ctx, b.by, id, kind, other))
}

func (b *Batch) Unlink(ctx context.Context, id, kind, other string) error {
	return b.change(ctx, id, ticket.Guard{}, "unlink", nil, unlink(Link{kind, other}))
}

func (b *Batch) Note(ctx context.Context, id, text string) error {
	if text == "" {
		b.err = errors.New("a note can't be empty")
	}
	return b.change(ctx, id, ticket.Guard{}, "note", []string{text}, func(*sql.Tx, *Ticket) (map[string]any, error) {
		return map[string]any{"note": text}, nil
	})
}

// Labelled is Store.Labelled as the batch sees it, its own changes included.
func (b *Batch) Labelled(ctx context.Context, label string) ([]Member, error) {
	return labelled(ctx, b.tx, label)
}

// Member is a ticket found by a label.
type Member struct {
	Ticket
	// Claimed is whether a run has ever claimed it, also if it was released
	// since.
	Claimed bool
}

// Labelled returns every ticket with label, whatever its status, in the order
// they were created.
func (s *Store) Labelled(ctx context.Context, label string) ([]Member, error) {
	return labelled(ctx, s.db, label)
}

func labelled(ctx context.Context, q querier, label string) ([]Member, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+columns+`,
		EXISTS(SELECT 1 FROM ticket_events WHERE ticket_id = t.id AND kind = 'claim')
		FROM tickets t WHERE t.id IN (SELECT ticket_id FROM ticket_labels WHERE label = ?)
		ORDER BY (SELECT seq FROM ticket_events WHERE ticket_id = t.id AND revision = 1)`, label)
	if err != nil {
		return nil, dbError(err)
	}
	defer rows.Close()
	var out []Member
	for rows.Next() {
		var m Member
		if m.Ticket, err = scanTicket(rows, &m.Claimed); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Advance hands a ticket that a run holds on to its next stage: the stage
// label moves from from ("" for a ticket with none) to to, the claim is
// released and the approval is removed, all in one event of kind release. The
// caller has checked that the run finished.
//
// With flow, which the operator saw, the same transaction approves the ticket
// to run it, provided the ticket goes there now.
func (s *Store) Advance(ctx context.Context, by Actor, id string, g ticket.Guard, from, to, flow string) (Ticket, error) {
	if err := operatorOnly(by, "advance"); err != nil {
		return Ticket{}, err
	}
	var out Ticket
	err := s.batch(ctx, by, nil, func(b *Batch) error {
		err := b.change(ctx, id, g, "release", []string{to}, func(_ *sql.Tx, t *Ticket) (map[string]any, error) {
			return s.advance(t, from, to)
		})
		if err != nil {
			return err
		}
		if out, err = s.get(ctx, b.tx, id); err != nil || flow == "" {
			return err
		}
		if err := s.approvable(ctx, out, flow); err != nil {
			return err
		}
		err = b.change(ctx, id, ticket.Guard{}, "label", nil, s.label(ctx, by, s.approveLabel,
			func(context.Context, Ticket) (string, error) { return flow, nil }))
		if err != nil {
			return err
		}
		out, err = s.get(ctx, b.tx, id)
		return err
	})
	if err != nil {
		return Ticket{}, err
	}
	return out, nil
}

// advance is the change Advance makes to t.
func (s *Store) advance(t *Ticket, from, to string) (map[string]any, error) {
	if t.Status != StatusInProgress || !strings.HasPrefix(t.Assignee, ticket.ClaimPrefix) {
		return nil, fmt.Errorf("%s is %s, not held by a run", t.ID, t.Status)
	}
	var stages []string
	for _, l := range t.Labels {
		if strings.HasPrefix(l, config.StageLabel) {
			stages = append(stages, l)
		}
	}
	if from == "" && len(stages) > 0 || from != "" && !slices.Equal(stages, []string{config.StageLabel + from}) {
		return nil, ticket.ErrChanged
	}
	data := map[string]any{"from": t.Assignee, "stage_from": from, "stage_to": to,
		"approval_removed": slices.Contains(t.Labels, s.approveLabel)}
	t.Labels = slices.DeleteFunc(t.Labels, func(l string) bool { return l == s.approveLabel || l == config.StageLabel+from })
	t.Labels = append(t.Labels, config.StageLabel+to)
	t.Status, t.Assignee = StatusOpen, ""
	return data, nil
}

// approvable refuses an approval for flow if t goes anywhere else.
func (s *Store) approvable(ctx context.Context, t Ticket, flow string) error {
	d, err := s.decide(ctx, t.Common())
	switch {
	case err != nil:
		return err
	case d.Flow == "":
		return fmt.Errorf("%s would have no flow to approve it for: %s; nothing was changed", t.ID, d.Why)
	case d.Flow != flow:
		return fmt.Errorf("%s would go to %s, not %s; nothing was changed", t.ID, d.Flow, flow)
	}
	return nil
}
