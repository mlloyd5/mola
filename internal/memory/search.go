package memory

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/ticketdb"
)

// Kinds are what search looks in, in the order it shows them.
var Kinds = []string{"output", "error", "prompt", "ticket", "note", "finding"}

// Writers are who can have written a text. A prompt is always mixed: it holds
// the flow's words, the event's and earlier outputs.
var Writers = []string{"operator", "run", "mixed"}

// maxWords limits a search of tickets for every word, which has a SELECT for
// each. It is well under the 500 that SQLite allows in a compound one.
const maxWords = 100

// maxAny keeps an -any search for a long text, such as a whole task, to a few
// seconds in a large index. The time grows with the words.
const maxAny = 500

// Search says what to look for. Empty fields don't filter.
type Search struct {
	Words  string
	Any    bool // one of the words is enough
	Kinds  []string
	Writer string
	Since  time.Time
	Ticket string
	Flow   string
	Not    string // a run to leave out: the one that asks
	Limit  int    // hits of each kind
}

// Unused counts the different words an -any search leaves out: those after the
// first maxAny.
func (s Search) Unused() int {
	if !s.Any {
		return 0
	}
	return max(0, len(ticketdb.Quoted(s.Words))-maxAny)
}

// Hit is one text that holds the words, and where it came from.
type Hit struct {
	RunID  string `json:"run_id,omitempty"`
	Seq    int    `json:"seq,omitempty"`
	Branch *int   `json:"branch,omitempty"` // of a parallel step, or -2 for its judge
	Step   string `json:"step,omitempty"`
	Flow   string `json:"flow,omitempty"`
	Ticket string `json:"ticket_id,omitempty"`
	Title  string `json:"title,omitempty"` // the ticket's
	At     string `json:"at"`
	Writer string `json:"writer"`
	// Score is bm25, higher is better. The two indexes rate their own texts,
	// so a ticket's score says nothing about an output's.
	Score float64 `json:"score"`
	Text  string  `json:"text"` // the words around the match, of any length
	Match int     `json:"-"`    // where in Text the first match starts

	row int64
}

// Group is what search found of one kind, best first.
type Group struct {
	Kind  string `json:"kind"`
	Total int    `json:"total"`
	Hits  []Hit  `json:"hits"`
}

// Search looks for words in every kind asked for.
func (m *Memory) Search(ctx context.Context, s Search) ([]Group, error) {
	words := ticketdb.Quoted(s.Words)
	if len(words) == 0 {
		return nil, errors.New("nothing to search for: give at least one word with a letter or digit")
	}
	words = words[:len(words)-s.Unused()]
	kinds := s.Kinds
	if len(kinds) == 0 {
		kinds = Kinds
	}
	if !s.Any && len(words) > maxWords && slices.Contains(kinds, "ticket") {
		return nil, fmt.Errorf("a search for every word takes at most %d different words, not %d: use fewer, or -any", maxWords, len(words))
	}
	var out []Group
	for _, kind := range Kinds {
		if !slices.Contains(kinds, kind) {
			continue
		}
		g, err := m.group(ctx, s, kind, words)
		if err != nil {
			return nil, fmt.Errorf("search %ss: %w", kind, err)
		}
		out = append(out, g)
	}
	return out, nil
}

func (m *Memory) group(ctx context.Context, s Search, kind string, words []string) (Group, error) {
	g := Group{Kind: kind, Hits: []Hit{}}
	match := strings.Join(words, " ") // FTS5 reads a space as AND
	if s.Any || kind == "ticket" {
		match = strings.Join(words, " OR ")
	}
	q := s.sql(kind, match, words)
	rows, err := m.conn.QueryContext(ctx, q.text, q.args...)
	if err != nil {
		return g, err
	}
	defer rows.Close()
	// Two fields of a ticket are one hit. The index doesn't say which note a
	// row is from, so two notes with the same text each match both rows.
	seen := map[string]bool{}
	for rows.Next() {
		var h Hit
		var branch, revision int
		if err := rows.Scan(&h.row, &h.Score, &h.RunID, &h.Seq, &branch, &h.Step, &h.Flow, &h.Ticket, &h.Title, &h.At, &h.Writer, &revision); err != nil {
			return g, err
		}
		if kind == "ticket" || kind == "note" {
			key := fmt.Sprint(h.Ticket, " ", revision)
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		g.Total++
		if len(g.Hits) == s.Limit {
			continue // still counting
		}
		h.Score = -h.Score
		if branch != -1 {
			h.Branch = &branch
		}
		g.Hits = append(g.Hits, h)
	}
	if err := rows.Err(); err != nil {
		return g, err
	}
	rows.Close()
	index, column := "run_search", "6"
	if kind == "ticket" || kind == "note" {
		index, column = "ticket_search", "2"
	}
	for i := range g.Hits {
		h := &g.Hits[i]
		err := m.conn.QueryRowContext(ctx, "SELECT snippet("+index+","+column+",?,'','…',32) FROM "+index+" WHERE "+index+" MATCH ? AND rowid=?", mark, match, h.row).Scan(&h.Text)
		if err != nil {
			return g, err
		}
		h.Match = max(0, strings.Index(h.Text, mark))
		h.Text = strings.ReplaceAll(h.Text, mark, "")
	}
	return g, nil
}

// mark is what SQLite puts before a match. Unicode assigns it no character, so
// that programs can use it for this.
const mark = "\uFDD0"

// statement builds SQL with its arguments beside it.
type statement struct {
	text string
	args []any
}

func (q *statement) add(sql string, args ...any) {
	q.text += sql
	q.args = append(q.args, args...)
}

// filter adds a condition unless its value is empty.
func (q *statement) filter(sql, value string) {
	if value != "" {
		q.add(" AND "+sql, value)
	}
}

// sql selects the hits of one kind. CROSS JOIN makes SQLite start from the
// words rather than from the other table.
func (s Search) sql(kind, match string, words []string) statement {
	var q statement
	since := ""
	if !s.Since.IsZero() {
		// No zone suffix: saved times have fractions of a second or none, and
		// as text both sort after it.
		since = s.Since.UTC().Format("2006-01-02T15:04:05")
	}
	switch kind {
	case "ticket":
		q.add(`SELECT s.rowid,s.rank,'',0,-1,'','',t.ticket_id,t.title,t.updated_at,t.writer,0
 FROM ticket_search s CROSS JOIN tickets t ON t.ticket_id=s.ticket_id
 WHERE s.ticket_search MATCH ? AND s.field!='note'`, match)
		if !s.Any {
			// Each field is its own row, so MATCH can't ask for a ticket with
			// one word in its title and another in its description.
			per := make([]string, len(words))
			args := make([]any, len(words))
			for i, w := range words {
				per[i] = "SELECT ticket_id FROM ticket_search WHERE ticket_search MATCH ? AND field!='note'"
				args[i] = w
			}
			q.add(" AND t.ticket_id IN ("+strings.Join(per, " INTERSECT ")+")", args...)
		}
		q.filter("t.updated_at>=?", since)
		q.filter("t.ticket_id=?", s.Ticket)
		q.filter("t.ticket_id IN (SELECT ticket_id FROM runs WHERE flow=?)", s.Flow)
		q.filter("t.writer=?", s.Writer)
	case "note":
		q.add(`SELECT s.rowid,s.rank,n.run_id,0,-1,'',coalesce((SELECT flow FROM runs r WHERE r.run_id=n.run_id),''),n.ticket_id,t.title,n.at,n.writer,n.revision
 FROM ticket_search s CROSS JOIN notes n ON n.ticket_id=s.ticket_id AND n.text=s.body CROSS JOIN tickets t ON t.ticket_id=n.ticket_id
 WHERE s.ticket_search MATCH ? AND s.field='note'`, match)
		q.filter("n.at>=?", since)
		q.filter("n.ticket_id=?", s.Ticket)
		q.filter("n.run_id IN (SELECT run_id FROM runs WHERE flow=?)", s.Flow)
		q.filter("n.writer=?", s.Writer)
		q.filter("n.run_id!=?", s.Not)
	default:
		writer := "run"
		if kind == "prompt" {
			writer = "mixed"
		}
		q.add(`SELECT s.rowid,s.rank,s.run_id,s.seq,s.branch,s.step,r.flow,r.ticket_id,'',s.at,?,0
 FROM run_search s CROSS JOIN runs r ON r.run_id=s.run_id
 WHERE s.run_search MATCH ? AND s.kind=?`, writer, match, kind)
		q.filter("s.at>=?", since)
		q.filter("r.ticket_id=?", s.Ticket)
		q.filter("r.flow=?", s.Flow)
		q.filter("'"+writer+"'=?", s.Writer)
		q.filter("s.run_id!=?", s.Not)
	}
	q.add(" ORDER BY s.rank,s.rowid DESC")
	return q
}
