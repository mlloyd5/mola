package ticketdb

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/ticket"
)

// Export and import move a whole store as JSONL: one ticket per line, sorted
// by ID, with its labels, links and every event. Mola writes the file and
// never runs Git on it; Git is a view, never the source of truth.

// Record is one line of an export: a ticket as show -json gives it, without
// notes, followed by its history.
type Record struct {
	Ticket
	Events []Entry `json:"events"`

	line int // where it was read, for errors
}

// Entry is one event of a Record. The store's sequence number is left out:
// an import numbers events again in ID and revision order.
type Entry struct {
	Revision int64           `json:"revision,string"`
	At       string          `json:"at"`
	Actor    string          `json:"actor"`
	Kind     string          `json:"kind"`
	Data     json.RawMessage `json:"data"`
}

var eventKinds = []string{"create", "edit", "label", "unlabel", "link", "unlink", "claim",
	"release", "close", "reopen", "defer", "note"}

// Export writes every ticket as one JSON line, sorted by ID, and returns how
// many it wrote. The same store always gives the same bytes. It reads in one
// statement, so it sees one version of the store.
func (s *Store) Export(ctx context.Context, w io.Writer) (int, error) {
	// data is passed as a string so its stored bytes come back unchanged.
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+`,
		(SELECT json_group_array(json_object('revision', revision, 'at', at, 'actor', actor, 'kind', kind, 'data', data))
			FROM (SELECT revision, at, actor, kind, data FROM ticket_events WHERE ticket_id = t.id ORDER BY revision))
		FROM tickets t ORDER BY t.id`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	bw := bufio.NewWriter(w)
	n := 0
	for rows.Next() {
		var events string
		t, err := scanTicket(rows, &events)
		if err != nil {
			return n, err
		}
		var es []struct {
			Revision int64  `json:"revision"`
			At       string `json:"at"`
			Actor    string `json:"actor"`
			Kind     string `json:"kind"`
			Data     string `json:"data"`
		}
		if err := json.Unmarshal([]byte(events), &es); err != nil {
			return n, err
		}
		r := Record{Ticket: t, Events: make([]Entry, len(es))}
		for i, e := range es {
			r.Events[i] = Entry{e.Revision, e.At, e.Actor, e.Kind, json.RawMessage(e.Data)}
		}
		b, err := json.Marshal(r)
		if err != nil {
			return n, err
		}
		bw.Write(b)
		if err := bw.WriteByte('\n'); err != nil {
			return n, err
		}
		n++
	}
	if err := rows.Err(); err != nil {
		return n, err
	}
	return n, bw.Flush()
}

// ReadExport parses an export and checks it as Import will, before any store
// is opened, so a refused file creates nothing. Blank lines are skipped.
func ReadExport(o Options, r io.Reader) ([]Record, error) {
	s, err := settings(o)
	if err != nil {
		return nil, err
	}
	var recs []Record
	err = eachLine(r, func(line int, b []byte) error {
		rec, err := s.parseRecord(b)
		rec.line = line
		recs = append(recs, rec)
		return err
	})
	if err != nil {
		return nil, err
	}
	return recs, s.check(recs)
}

// eachLine calls fn with each line that isn't blank, numbered from 1, and
// puts the line number in front of fn's error.
func eachLine(r io.Reader, fn func(line int, b []byte) error) error {
	br := bufio.NewReader(r)
	for line := 1; ; line++ {
		b, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(b)) > 0 {
			if ferr := fn(line, b); ferr != nil {
				return fmt.Errorf("line %d: %w", line, ferr)
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (s *Store) parseRecord(b []byte) (Record, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var r Record
	if err := dec.Decode(&r); err != nil {
		return Record{}, s.jsonError(err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Record{}, errors.New("more than one JSON value on the line")
	}
	return r, nil
}

// jsonError is err without a field name from the file, which could be
// anything, unless it is a plain word.
func (s *Store) jsonError(err error) error {
	name, ok := strings.CutPrefix(err.Error(), "json: unknown field ")
	if !ok {
		return err
	}
	name = strings.Trim(name, `"`)
	if name == "_type" || name == "issue_type" {
		return errors.New("this looks like bd export output; use mola ticket import -from-beads")
	}
	return fmt.Errorf("unknown field %s", s.shown(name))
}

// check refuses records that couldn't have come from a store: every field,
// link and event must be one the store would have written, and every piece
// of text must pass the secret scanner.
func (s *Store) check(recs []Record) error {
	ids := map[string]bool{}
	for i := range recs {
		r := &recs[i]
		if err := s.checkRecord(r); err != nil {
			return s.at(r, err)
		}
		if ids[r.ID] {
			return s.at(r, errors.New("the ticket ID is used twice"))
		}
		ids[r.ID] = true
	}
	for i := range recs {
		for _, l := range recs[i].Links {
			if !ids[l.Other] {
				return s.at(&recs[i], fmt.Errorf("it links to %s, which isn't among the tickets imported", s.shown(l.Other)))
			}
		}
	}
	if r, id := waitCycle(recs); r != nil {
		return s.at(r, fmt.Errorf("its waits_for links form a cycle through %s", id))
	}
	return nil
}

// at names where r was read and, when it is safe to show, its ID.
func (s *Store) at(r *Record, err error) error {
	if id := s.shown(r.ID); id != "(not shown)" && ticket.ValidID(r.ID) {
		return fmt.Errorf("line %d, ticket %s: %w", r.line, id, err)
	}
	return fmt.Errorf("line %d: %w", r.line, err)
}

func (s *Store) checkRecord(r *Record) error {
	if !ticket.ValidID(r.ID) {
		return errors.New("the ticket ID must be letters, digits, '.', '_' or '-', starting with a letter or digit")
	}
	if f := s.secrets.First(r.ID); f != nil {
		return fmt.Errorf("the ticket ID looks like a secret (%s); nothing was written", f.Kind)
	}
	if err := s.checkFields(r.Ticket); err != nil {
		return err
	}
	if !slices.Contains(Statuses, r.Status) {
		return fmt.Errorf("unknown status %s (want one of %v)", s.shown(r.Status), Statuses)
	}
	for _, f := range []struct {
		name, v  string
		optional bool
	}{{"created_at", r.CreatedAt, false}, {"updated_at", r.UpdatedAt, false},
		{"defer_until", r.DeferUntil, true}, {"closed_at", r.ClosedAt, true}} {
		if err := s.checkTime(f.name, f.v, f.optional); err != nil {
			return err
		}
	}
	if r.CreatedBy == "" {
		return errors.New("created_by is empty")
	}
	for i, l := range r.Labels {
		if l == "" {
			return errors.New("a label is empty")
		}
		if slices.Contains(r.Labels[:i], l) {
			return errors.New("a label is listed twice")
		}
	}
	for i, l := range r.Links {
		if err := s.checkLinkKind(Operator, l.Kind); err != nil {
			return err
		}
		if l.Other == r.ID {
			return errors.New("it links to itself")
		}
		if slices.Contains(r.Links[:i], l) {
			return errors.New("a link is listed twice")
		}
	}
	if r.Revision < 1 || int64(len(r.Events)) != r.Revision {
		return fmt.Errorf("revision %d needs exactly that many events, one per revision; it has %d", r.Revision, len(r.Events))
	}
	for i, e := range r.Events {
		if e.Revision != int64(i+1) {
			return fmt.Errorf("event %d has revision %d; events must be revisions 1, 2, 3 and so on", i+1, e.Revision)
		}
		if !slices.Contains(eventKinds, e.Kind) {
			return fmt.Errorf("event %d has unknown kind %s", e.Revision, s.shown(e.Kind))
		}
		if err := s.checkTime(fmt.Sprintf("event %d at", e.Revision), e.At, false); err != nil {
			return err
		}
		if e.Actor == "" {
			return fmt.Errorf("event %d has no actor", e.Revision)
		}
		if !isObject(e.Data) {
			return fmt.Errorf("event %d data isn't a JSON object", e.Revision)
		}
	}
	return s.scanRecord(r)
}

func isObject(b json.RawMessage) bool {
	var m map[string]any
	return json.Unmarshal(b, &m) == nil && m != nil
}

// checkTime accepts the store's one time layout only, so times still compare
// as text.
func (s *Store) checkTime(name, v string, optional bool) error {
	if v == "" && optional {
		return nil
	}
	if t, err := time.Parse(layout, v); err != nil || t.Format(layout) != v {
		return fmt.Errorf("%s %s isn't a UTC time like 2026-01-02T15:04:05Z", name, s.shown(v))
	}
	return nil
}

// scanRecord runs every piece of text in r, event data included, through
// the secret scanner, and names the field, never the value.
func (s *Store) scanRecord(r *Record) error {
	fields := []struct{ name, text string }{
		{"title", r.Title}, {"description", r.Description}, {"acceptance", r.Acceptance},
		{"assignee", r.Assignee}, {"created_by", r.CreatedBy},
	}
	for _, l := range r.Labels {
		fields = append(fields, struct{ name, text string }{"a label", l})
	}
	for _, e := range r.Events {
		fields = append(fields, struct{ name, text string }{fmt.Sprintf("event %d actor", e.Revision), e.Actor})
		var data any
		if err := json.Unmarshal(e.Data, &data); err != nil {
			return err
		}
		for _, t := range texts(data) {
			fields = append(fields, struct{ name, text string }{fmt.Sprintf("event %d (%s) data", e.Revision, e.Kind), t})
		}
	}
	for _, f := range fields {
		if err := s.scanField(f.name, f.text); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) scanField(name, text string) error {
	if f := s.secrets.First(text); f != nil {
		return fmt.Errorf("%s: refusing to import a likely secret (%s on line %d of the text); nothing was written", name, f.Kind, f.Line)
	}
	return nil
}

// texts returns every string in v, keys included.
func texts(v any) []string {
	switch v := v.(type) {
	case string:
		return []string{v}
	case []any:
		var out []string
		for _, e := range v {
			out = append(out, texts(e)...)
		}
		return out
	case map[string]any:
		var out []string
		for k, e := range v {
			out = append(append(out, k), texts(e)...)
		}
		return out
	}
	return nil
}

// waitCycle returns a record on a cycle of waits_for links and the ID where
// the cycle closes, or nil.
func waitCycle(recs []Record) (*Record, string) {
	next := map[string][]string{}
	byID := map[string]*Record{}
	for i := range recs {
		byID[recs[i].ID] = &recs[i]
		for _, l := range recs[i].Links {
			if l.Kind == WaitsFor {
				next[recs[i].ID] = append(next[recs[i].ID], l.Other)
			}
		}
	}
	const visiting, done = 1, 2
	state := map[string]int{}
	var visit func(id string) string
	visit = func(id string) string {
		switch state[id] {
		case visiting:
			return id
		case done:
			return ""
		}
		state[id] = visiting
		for _, o := range next[id] {
			if c := visit(o); c != "" {
				return c
			}
		}
		state[id] = done
		return ""
	}
	for _, id := range slices.Sorted(maps.Keys(byID)) {
		if c := visit(id); c != "" {
			return byID[c], c
		}
	}
	return nil, ""
}

// ErrNotEmpty refuses an import into a store that already has tickets.
var ErrNotEmpty = errors.New("tickets.db already has tickets; import only fills an empty store, so nothing was written")

// Import fills an empty store with recs in one transaction. IDs, revisions,
// events, timestamps, statuses and assignees are kept, so event IDs
// (<id>@<revision>) and a run's claim read as they did. recs are checked
// again first; a store with any ticket is refused.
func (s *Store) Import(ctx context.Context, recs []Record) error {
	if err := s.check(recs); err != nil {
		return err
	}
	recs = slices.Clone(recs)
	slices.SortFunc(recs, func(a, b Record) int { return cmp.Compare(a.ID, b.ID) })
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return busy(err)
	}
	defer tx.Rollback()
	var has bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tickets)`).Scan(&has); err != nil {
		return err
	}
	if has {
		return ErrNotEmpty
	}
	for _, r := range recs {
		_, err := tx.ExecContext(ctx, `INSERT INTO tickets(id, title, description, acceptance, type, priority,
			status, assignee, defer_until, revision, created_by, created_at, updated_at, closed_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, nullif(?, ''), ?, ?, ?, ?, nullif(?, ''))`,
			r.ID, r.Title, r.Description, r.Acceptance, r.Type, r.Priority, r.Status, r.Assignee,
			r.DeferUntil, r.Revision, r.CreatedBy, r.CreatedAt, r.UpdatedAt, r.ClosedAt)
		if err != nil {
			return err
		}
	}
	// Links need both tickets.
	for _, r := range recs {
		if err := save(ctx, tx, Ticket{}, r.Ticket); err != nil {
			return err
		}
		if err := refreshSearch(ctx, tx, Ticket{}, r.Ticket, nil); err != nil {
			return err
		}
		for _, e := range r.Events {
			// Marshal compacts the data the way the store writes it.
			data, err := json.Marshal(e.Data)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO ticket_events(ticket_id, revision, at, actor, kind, data)
				VALUES(?, ?, ?, ?, ?, ?)`, r.ID, e.Revision, e.At, e.Actor, e.Kind, string(data)); err != nil {
				return err
			}
			var d struct {
				Note any `json:"note"`
			}
			if err := json.Unmarshal(data, &d); err != nil {
				return err
			}
			if note, _ := d.Note.(string); note != "" {
				if err := index(ctx, tx, r.ID, "note", note); err != nil {
					return err
				}
			}
		}
	}
	return tx.Commit()
}
