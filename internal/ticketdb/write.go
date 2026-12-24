package ticketdb

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"unicode/utf8"

	"github.com/mlloyd5/mola/internal/ticket"
)

// update changes t in memory and returns the event's data. It may query tx
// to check a rule; change writes the result.
type update func(tx *sql.Tx, t *Ticket) (data map[string]any, err error)

// errNoop from an update means the ticket already reads as asked: change
// writes nothing and the revision doesn't move.
var errNoop = errors.New("nothing to change")

// change applies fn to ticket id inside BEGIN IMMEDIATE, provided the guard
// holds. It increases the revision, sets updated_at, writes one event, and
// refreshes the search rows. A failed guard returns ticket.ErrChanged and
// writes nothing. Text and the actor are checked by the secret scanner before
// anything is written.
func (s *Store) change(ctx context.Context, id string, g ticket.Guard, by Actor, kind string, text []string, fn update) (Ticket, error) {
	if err := s.scan(append(text, by.Run)...); err != nil {
		return Ticket{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Ticket{}, dbError(err)
	}
	defer tx.Rollback()
	t, err := s.changeIn(ctx, tx, id, g, by, kind, fn)
	if errors.Is(err, errNoop) {
		tx.Rollback()
		return s.Get(ctx, id)
	}
	if err != nil {
		return Ticket{}, err
	}
	return t, tx.Commit()
}

// changeIn is change inside the caller's transaction, which must roll back
// on any error, errNoop included: the revision has already moved.
func (s *Store) changeIn(ctx context.Context, tx *sql.Tx, id string, g ticket.Guard, by Actor, kind string, fn update) (Ticket, error) {
	at := now()
	where, args := guard(g)
	// The guard is part of the UPDATE, so two writers can't both pass it.
	// updated_at never goes back, even if the clock does: import refuses a
	// ticket updated before it was created. Times compare as text.
	var rev int64
	err := tx.QueryRowContext(ctx, `UPDATE tickets SET revision = revision + 1, updated_at = max(?, updated_at) WHERE id = ?`+where+` RETURNING revision`,
		append([]any{at, id}, args...)...).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return Ticket{}, s.missing(ctx, tx, id)
	}
	if err != nil {
		return Ticket{}, dbError(err)
	}
	before, err := s.get(ctx, tx, id)
	if err != nil {
		return Ticket{}, err
	}
	after := before
	after.Labels, after.Links = slices.Clone(before.Labels), slices.Clone(before.Links)
	data, err := fn(tx, &after)
	if err != nil {
		return Ticket{}, err
	}
	sortTicket(&after)
	if err := save(ctx, tx, before, after); err != nil {
		return Ticket{}, err
	}
	if err := addEvent(ctx, tx, id, rev, at, by, kind, data); err != nil {
		return Ticket{}, err
	}
	return after, refreshSearch(ctx, tx, before, after, data)
}

// sortTicket orders labels and links as a read returns them.
func sortTicket(t *Ticket) {
	slices.Sort(t.Labels)
	slices.SortFunc(t.Links, func(a, b Link) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Other, b.Other))
	})
}

// guard returns the WHERE terms for g. A revision that isn't a number can't
// match a native ticket.
func guard(g ticket.Guard) (string, []any) {
	var where string
	var args []any
	if g.Revision != "" {
		rev, err := strconv.ParseInt(g.Revision, 10, 64)
		if err != nil {
			return " AND 0", nil
		}
		where, args = where+" AND revision = ?", append(args, rev)
	}
	if g.Status != nil {
		where, args = where+" AND status = ?", append(args, *g.Status)
	}
	if g.Assignee != nil {
		where, args = where+" AND assignee = ?", append(args, *g.Assignee)
	}
	return where, args
}

func (s *Store) missing(ctx context.Context, q querier, id string) error {
	var exists bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tickets WHERE id = ?)`, id).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return ticket.ErrChanged
	}
	return s.noTicket(id)
}

// scan refuses text that must not be stored.
func (s *Store) scan(text ...string) error {
	for _, t := range text {
		// It would read back with U+FFFD in its place, so a label couldn't
		// be found again to remove it.
		if !utf8.ValidString(t) {
			return errors.New("the text isn't valid UTF-8; nothing was written")
		}
		if f := s.secrets.First(t); f != nil {
			return fmt.Errorf("refusing to store a likely secret (%s on line %d of the text); nothing was written", f.Kind, f.Line)
		}
	}
	return nil
}

// save writes the fields, labels and links that differ between before and
// after.
func save(ctx context.Context, tx *sql.Tx, before, after Ticket) error {
	_, err := tx.ExecContext(ctx, `UPDATE tickets SET title = ?, description = ?, acceptance = ?, type = ?,
		priority = ?, status = ?, assignee = ?, defer_until = nullif(?, ''), closed_at = nullif(?, '')
		WHERE id = ?`, after.Title, after.Description, after.Acceptance, after.Type, after.Priority,
		after.Status, after.Assignee, after.DeferUntil, after.ClosedAt, after.ID)
	if err != nil {
		return err
	}
	for _, l := range after.Labels {
		if !slices.Contains(before.Labels, l) {
			if _, err := tx.ExecContext(ctx, `INSERT INTO ticket_labels(ticket_id, label) VALUES(?, ?)`, after.ID, l); err != nil {
				return err
			}
		}
	}
	for _, l := range before.Labels {
		if !slices.Contains(after.Labels, l) {
			if _, err := tx.ExecContext(ctx, `DELETE FROM ticket_labels WHERE ticket_id = ? AND label = ?`, after.ID, l); err != nil {
				return err
			}
		}
	}
	for _, l := range after.Links {
		if !slices.Contains(before.Links, l) {
			if err := insertLink(ctx, tx, after.ID, l); err != nil {
				return err
			}
		}
	}
	for _, l := range before.Links {
		if !slices.Contains(after.Links, l) {
			if _, err := tx.ExecContext(ctx, `DELETE FROM ticket_links WHERE ticket_id = ? AND other_id = ? AND kind = ?`, after.ID, l.Other, l.Kind); err != nil {
				return err
			}
		}
	}
	return nil
}

func insertLink(ctx context.Context, tx *sql.Tx, id string, l Link) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO ticket_links(ticket_id, other_id, kind) VALUES(?, ?, ?)`, id, l.Other, l.Kind)
	return err
}

func addEvent(ctx context.Context, tx *sql.Tx, id string, rev int64, at string, by Actor, kind string, data map[string]any) error {
	if data == nil {
		data = map[string]any{}
	}
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO ticket_events(ticket_id, revision, at, actor, kind, data) VALUES(?, ?, ?, ?, ?, ?)`,
		id, rev, at, by.String(), kind, string(b))
	return err
}

// refreshSearch replaces the rows of the text fields that changed and adds a
// row for a note. Note rows are never removed.
func refreshSearch(ctx context.Context, tx *sql.Tx, before, after Ticket, data map[string]any) error {
	for _, f := range []struct{ name, old, new string }{
		{"title", before.Title, after.Title},
		{"description", before.Description, after.Description},
		{"acceptance", before.Acceptance, after.Acceptance},
	} {
		if f.old == f.new {
			continue
		}
		// The delete scans the whole table, since FTS5 can't index these
		// columns; skipping it when there is no old row keeps an import's
		// time linear in its tickets.
		if f.old != "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM ticket_search WHERE ticket_id = ? AND field = ?`, after.ID, f.name); err != nil {
				return err
			}
		}
		if err := index(ctx, tx, after.ID, f.name, f.new); err != nil {
			return err
		}
	}
	note, _ := data["note"].(string)
	return index(ctx, tx, after.ID, "note", note)
}

func index(ctx context.Context, tx *sql.Tx, id, field, body string) error {
	if body == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO ticket_search(ticket_id, field, body) VALUES(?, ?, ?)`, id, field, body)
	return err
}

// insert adds t under a new ID with revision 1 and its create event. The
// caller checks the rules and the text.
func (s *Store) insert(ctx context.Context, tx *sql.Tx, t Ticket, by Actor) (Ticket, error) {
	t.Revision, t.CreatedBy, t.Status = 1, by.String(), StatusOpen
	t.CreatedAt = now()
	t.UpdatedAt = t.CreatedAt
	sortTicket(&t)
	for tries := 0; ; tries++ {
		id, err := s.newID()
		if err != nil {
			return Ticket{}, err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO tickets(id, title, description, acceptance, type, priority,
			created_by, created_at, updated_at) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`,
			id, t.Title, t.Description, t.Acceptance, t.Type, t.Priority, t.CreatedBy, t.CreatedAt, t.UpdatedAt)
		if err != nil {
			return Ticket{}, dbError(err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return Ticket{}, err
		} else if n == 1 {
			t.ID = id
			break
		}
		if tries == 20 {
			return Ticket{}, fmt.Errorf("no free ticket ID with prefix %q", s.prefix)
		}
	}
	if err := save(ctx, tx, Ticket{}, t); err != nil {
		return Ticket{}, err
	}
	data := map[string]any{"title": t.Title, "description": t.Description, "acceptance": t.Acceptance,
		"type": t.Type, "priority": t.Priority, "labels": t.Labels, "links": t.Links}
	if err := s.recordApproval(ctx, &t, data); err != nil {
		return Ticket{}, err
	}
	if err := addEvent(ctx, tx, t.ID, 1, t.CreatedAt, by, "create", data); err != nil {
		return Ticket{}, err
	}
	return t, refreshSearch(ctx, tx, Ticket{}, t, nil)
}

// newID is the prefix and four base-36 characters, like mo-3f9k.
func (s *Store) newID() (string, error) {
	const digits = "0123456789abcdefghijklmnopqrstuvwxyz"
	b := make([]byte, 4)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(digits))))
		if err != nil {
			return "", err
		}
		b[i] = digits[n.Int64()]
	}
	return s.prefix + "-" + string(b), nil
}
