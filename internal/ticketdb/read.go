package ticketdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// Reads are single statements outside a transaction. Every transaction takes
// the write lock, so a read in one would wait for writers.

// Get returns one ticket.
func (s *Store) Get(ctx context.Context, id string) (Ticket, error) {
	return s.get(ctx, s.db, id)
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
// Times are to the second, so tickets created in the same one go by their
// create events' order; IDs are random.
func (s *Store) Ready(ctx context.Context) ([]Ticket, error) {
	return list(ctx, s.db, `SELECT `+columns+` FROM ready_tickets t ORDER BY t.priority, t.created_at,
		(SELECT seq FROM ticket_events WHERE ticket_id = t.id AND revision = 1)`)
}

// FiledBy returns the open or deferred, unclaimed tickets that run created.
// An empty run is refused: an Actor with none is the operator, and an unset variable
// must not select the operator's backlog.
func (s *Store) FiledBy(ctx context.Context, run string) ([]Ticket, error) {
	if run == "" {
		return nil, errors.New("a run ID is needed; an empty one would select the operator's tickets")
	}
	return list(ctx, s.db, filedBy, Actor{Run: run}.String())
}

const filedBy = `SELECT ` + columns + ` FROM tickets t
	WHERE t.created_by = ? AND t.status IN ('open', 'deferred') AND t.assignee = '' ORDER BY t.id`

// Words says how many of a search's words a ticket must hold.
type Words int

const (
	AllWords Words = iota // every word, each in any field or note
	AnyWord               // at least one word
)

// maxAllWords is well under the 500 parts SQLite allows in a compound SELECT,
// whose error for more says nothing useful.
const maxAllWords = 100

// Search returns up to limit tickets whose text or notes hold the words of
// query as w asks, best match first: by the bm25 rank of the ticket's best
// row for any of the words.
func (s *Store) Search(ctx context.Context, query string, w Words, limit int) ([]Ticket, error) {
	if limit < 1 {
		return nil, fmt.Errorf("search limit %d is less than 1", limit)
	}
	words := Quoted(query)
	if len(words) == 0 {
		return nil, nil
	}
	// Each field and note is its own row, so "every word" is an intersection
	// of per-word matches, not one MATCH, which needs all words in one row.
	args := []any{strings.Join(words, " OR ")}
	var where string
	if w == AllWords {
		if len(words) > maxAllWords {
			return nil, fmt.Errorf("a search takes at most %d different words, not %d", maxAllWords, len(words))
		}
		per := make([]string, len(words))
		for i, w := range words {
			per[i] = `SELECT ticket_id FROM ticket_search WHERE ticket_search MATCH ?`
			args = append(args, w)
		}
		where = ` WHERE t.id IN (` + strings.Join(per, ` INTERSECT `) + `)`
	}
	// rank is bm25; SQLite refuses bm25() inside the aggregate.
	return list(ctx, s.db, `SELECT `+columns+` FROM tickets t JOIN (
			SELECT ticket_id, min(score) AS score FROM (
				SELECT ticket_id, rank AS score FROM ticket_search WHERE ticket_search MATCH ?)
			GROUP BY ticket_id) m ON m.ticket_id = t.id`+where+`
		ORDER BY m.score, t.id LIMIT ?`, append(args, limit)...)
}

// Match is where a search found its words in a ticket.
type Match struct {
	Field string `json:"field"` // title, description, acceptance or note
	Text  string `json:"text"`  // the words around the match
}

// MatchIn returns the best match for any word of query in ticket id, or an
// empty Match for none. A match outside the title comes first, since a list
// of tickets shows titles anyway.
func (s *Store) MatchIn(ctx context.Context, query, id string) (Match, error) {
	var m Match
	words := Quoted(query)
	if len(words) == 0 {
		return m, nil
	}
	err := s.db.QueryRowContext(ctx, `SELECT field, snippet(ticket_search, 2, '', '', '…', 16) FROM ticket_search
		WHERE ticket_search MATCH ? AND ticket_id = ? ORDER BY field = 'title', rank LIMIT 1`,
		strings.Join(words, " OR "), id).Scan(&m.Field, &m.Text)
	if errors.Is(err, sql.ErrNoRows) {
		return m, nil
	}
	return m, err
}

// Quoted returns each word of query once, quoted so FTS5 reads it as text:
// unquoted, "mo-3f9k" is a column filter and fails. Quoted words are still
// stemmed. NUL splits words: FTS5 ends a string there and fails. A word with
// no letter or digit, such as & or -, is left out: FTS5 finds nothing in it to
// match, so a search for every word would never find a ticket.
func Quoted(query string) []string {
	var words []string
	seen := map[string]bool{}
	for _, w := range strings.FieldsFunc(query, func(r rune) bool { return unicode.IsSpace(r) || r == 0 }) {
		if !seen[w] && strings.ContainsFunc(w, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
			words = append(words, `"`+strings.ReplaceAll(w, `"`, `""`)+`"`)
		}
		seen[w] = true
	}
	return words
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
