package ticketdb

import (
	"context"
	"strings"
)

// Reads are single statements outside a transaction. Every transaction takes
// the write lock, so a read in one would wait for writers.

// Get returns one ticket.
func (s *Store) Get(ctx context.Context, id string) (Ticket, error) {
	return get(ctx, s.db, id)
}

// List returns tickets in any of the given statuses, or all tickets when none
// are given, by ID.
func (s *Store) List(ctx context.Context, statuses ...string) ([]Ticket, error) {
	q := `SELECT ` + columns + ` FROM tickets t`
	args := make([]any, len(statuses))
	for i, st := range statuses {
		args[i] = st
	}
	if len(statuses) > 0 {
		q += ` WHERE t.status IN (` + placeholders(len(statuses)) + `)`
	}
	return list(ctx, s.db, q+` ORDER BY t.id`, args...)
}

// Ready returns unassigned open tickets with no open blockers that aren't
// deferred into the future, approved or not, in the order they should run.
func (s *Store) Ready(ctx context.Context) ([]Ticket, error) {
	return list(ctx, s.db, `SELECT `+columns+` FROM ready_tickets t ORDER BY t.priority, t.created_at, t.id`)
}

// FiledBy returns the open or deferred, unclaimed tickets that run created.
func (s *Store) FiledBy(ctx context.Context, run string) ([]Ticket, error) {
	return list(ctx, s.db, `SELECT `+columns+` FROM tickets t
		WHERE t.created_by = ? AND t.status IN ('open', 'deferred') AND t.assignee = '' ORDER BY t.id`,
		Actor{run}.String())
}

// Search returns the tickets whose text or notes hold every word of query,
// best match first.
func (s *Store) Search(ctx context.Context, query string, limit int) ([]Ticket, error) {
	match := matchQuery(query)
	if match == "" {
		return nil, nil
	}
	// rank is bm25; SQLite refuses bm25() inside the aggregate.
	return list(ctx, s.db, `SELECT `+columns+` FROM tickets t JOIN (
			SELECT ticket_id, min(score) AS score FROM (
				SELECT ticket_id, rank AS score FROM ticket_search WHERE ticket_search MATCH ?)
			GROUP BY ticket_id) m ON m.ticket_id = t.id
		ORDER BY m.score, t.id LIMIT ?`, match, limit)
}

// matchQuery quotes each word so FTS5 reads it as text: unquoted, "mo-3f9k"
// is a column filter and fails. Quoted words are still stemmed.
func matchQuery(query string) string {
	words := strings.Fields(query)
	for i, w := range words {
		words[i] = `"` + strings.ReplaceAll(w, `"`, `""`) + `"`
	}
	return strings.Join(words, " ")
}

// Events returns a ticket's history, oldest first.
func (s *Store) Events(ctx context.Context, id string) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq, ticket_id, revision, at, actor, kind, data
		FROM ticket_events WHERE ticket_id = ? ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var data string
		if err := rows.Scan(&e.Seq, &e.TicketID, &e.Revision, &e.At, &e.Actor, &e.Kind, &data); err != nil {
			return nil, err
		}
		e.Data = []byte(data)
		out = append(out, e)
	}
	return out, rows.Err()
}
