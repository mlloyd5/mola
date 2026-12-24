package ticketdb

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Moving a project from Beads: bd export's tickets become records, mapped as
// docs/ticket-store.md decides, and go through the same checks and Import as
// a native export.

// beadsIssue is the part of a bd export line (bd 1.4.0) that Mola keeps.
type beadsIssue struct {
	Kind         string            `json:"_type"`
	ID           string            `json:"id"`
	Title        string            `json:"title"`
	Description  string            `json:"description"`
	Design       string            `json:"design"`
	Acceptance   string            `json:"acceptance_criteria"`
	Notes        string            `json:"notes"`
	Status       string            `json:"status"`
	Priority     *int              `json:"priority"`
	Type         string            `json:"issue_type"`
	Assignee     string            `json:"assignee"`
	CreatedAt    string            `json:"created_at"`
	CreatedBy    string            `json:"created_by"`
	UpdatedAt    string            `json:"updated_at"`
	ClosedAt     string            `json:"closed_at"`
	CloseReason  string            `json:"close_reason"`
	DeferUntil   string            `json:"defer_until"`
	Labels       []string          `json:"labels"`
	Dependencies []beadsDependency `json:"dependencies"`
	Comments     []beadsComment    `json:"comments"`
}

type beadsDependency struct {
	IssueID   string `json:"issue_id"`
	DependsOn string `json:"depends_on_id"`
	Type      string `json:"type"`
}

type beadsComment struct {
	Author    string `json:"author"`
	Text      string `json:"text"`
	CreatedAt string `json:"created_at"`
}

// beadsKept are the fields beadsIssue reads; beadsIgnored are fields with
// nothing to keep: the creator's email, a start time and counts.
var (
	beadsKept = []string{"_type", "id", "title", "description", "design", "acceptance_criteria", "notes",
		"status", "priority", "issue_type", "assignee", "created_at", "created_by", "updated_at", "closed_at",
		"close_reason", "defer_until", "labels", "dependencies", "comments"}
	beadsIgnored = []string{"owner", "started_at", "dependency_count", "dependent_count", "comment_count"}
)

// bd's default close reason, which says nothing.
const beadsDefaultCloseReason = "Closed"

// beadsActor writes the notes whose author Beads doesn't record.
const beadsActor = "beads"

// Mapped counts tickets, links or notes that came from one Beads value.
// From and To are equal when nothing was mapped.
type Mapped struct {
	What, From, To string
	N              int
}

// BeadsSummary is what an import from Beads did, for the operator to compare
// with mola route.
type BeadsSummary struct {
	Tickets, Events int
	Mapped          []Mapped       // status, type, link and note, in that order
	NotImported     map[string]int // a Beads field nothing reads, and on how many tickets
	// Links to tickets bd export leaves out (external:, wisps, gates,
	// infrastructure), by Beads kind and target, and from how many tickets.
	LinksDropped map[[2]string]int
	// Open or deferred tickets with an assignee, which Beads allows: they
	// wait until mola ticket release clears it.
	Assigned []string
}

// FromBeads turns bd export output into records: blocked becomes deferred,
// deferred with a date open with that date, blocks, conditional-blocks and
// waits-for waits_for, parent-child parent, discovered-from discovered_from
// and any other dependency related. A dependency on a ticket bd export left out is
// dropped and counted. A type the store lacks is refused unless defaultType
// is given. Notes become one note event and each comment another; design
// text and a close reason other than bd's default become notes too, all in
// time order. Every text field is scanned, and an error names the line, the
// ticket and the Beads field, never the value. Every ticket that can't be
// imported is reported at once. A mola ticket export is refused outright,
// since mapping it as Beads would drop its history.
func FromBeads(ctx context.Context, o Options, export []byte, defaultType string) ([]Record, BeadsSummary, error) {
	s, err := settings(o)
	if err != nil {
		return nil, BeadsSummary{}, err
	}
	if defaultType != "" && !slices.Contains(Types, defaultType) {
		return nil, BeadsSummary{}, fmt.Errorf("unknown default type %s (want one of %v)", s.shown(defaultType), Types)
	}
	sum := BeadsSummary{NotImported: map[string]int{}, LinksDropped: map[[2]string]int{}}
	var issues []beadsIssue
	var lines []int // of issues
	var errs []error
	// Line numbers help with a file the operator passed; for bd export run
	// by the import they at least order the problems.
	err = eachLine(bytes.NewReader(export), func(line int, b []byte) error {
		var fields map[string]json.RawMessage
		var bi beadsIssue
		if err := json.Unmarshal(b, &fields); err != nil {
			errs = append(errs, fmt.Errorf("line %d: this isn't a bd export ticket: %w", line, err))
			return nil
		}
		_, events := fields["events"]
		_, typ := fields["type"]
		_, issueType := fields["issue_type"]
		if events || typ && !issueType {
			return errors.New("this looks like mola ticket export output; use mola ticket import <file> without -from-beads")
		}
		if err := json.Unmarshal(b, &bi); err != nil {
			errs = append(errs, s.atBeads(line, bi.ID, err))
			return nil
		}
		for k := range fields {
			if !slices.Contains(beadsKept, k) && !slices.Contains(beadsIgnored, k) {
				sum.NotImported[s.shown(k)]++
			}
		}
		issues, lines = append(issues, bi), append(lines, line)
		return nil
	})
	if err != nil {
		return nil, BeadsSummary{}, err
	}
	exported := map[string]bool{}
	for _, bi := range issues {
		if bi.Kind == "" || bi.Kind == "issue" {
			exported[bi.ID] = true
		}
	}
	counts := map[[3]string]int{}
	var recs []Record
	for i, bi := range issues {
		r, err := s.fromBeads(ctx, bi, defaultType, exported, counts, sum.LinksDropped)
		if err != nil {
			errs = append(errs, s.atBeads(lines[i], bi.ID, err))
			continue
		}
		r.line = lines[i]
		recs = append(recs, r)
		sum.Events += len(r.Events)
	}
	// Links are checked only once every ticket maps, so a refused ticket
	// isn't also reported as missing.
	if errs = append(errs, s.checkEach(recs)...); len(errs) > 0 {
		return nil, BeadsSummary{}, Refused(errs)
	}
	if err := s.check(recs); err != nil {
		return nil, BeadsSummary{}, err
	}
	sum.Tickets = len(recs)
	order := []string{"status", "type", "link", "note"}
	for k, n := range counts {
		sum.Mapped = append(sum.Mapped, Mapped{k[0], k[1], k[2], n})
	}
	slices.SortFunc(sum.Mapped, func(a, b Mapped) int {
		return cmp.Or(cmp.Compare(slices.Index(order, a.What), slices.Index(order, b.What)),
			cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To))
	})
	sum.Assigned = Assigned(recs)
	return recs, sum, nil
}

// atBeads names the line, and the ticket when that is safe.
func (s *Store) atBeads(line int, id string, err error) error {
	if shown := s.shown(id); shown != "(not shown)" {
		return fmt.Errorf("line %d, ticket %s: %w", line, shown, err)
	}
	return fmt.Errorf("line %d: %w", line, err)
}

var beadsStatuses = map[string]string{
	"open": StatusOpen, "in_progress": StatusInProgress, "blocked": StatusDeferred,
	"deferred": StatusDeferred, "closed": StatusClosed,
}

// beadsLink maps a Beads dependency kind. conditional-blocks (run only if
// the other fails) holds a ticket back until the other closes, as blocks
// does. waits-for holds it back while the other has open children, which a
// link can't say; waiting for the other to close is the nearest that doesn't
// start work early. The other kinds don't hold anything back in Beads.
func beadsLink(kind string) string {
	switch kind {
	case "blocks", "conditional-blocks", "waits-for":
		return WaitsFor
	case "parent-child":
		return Parent
	case "discovered-from":
		return DiscoveredFrom
	}
	return Related
}

func (s *Store) fromBeads(ctx context.Context, bi beadsIssue, defaultType string, exported map[string]bool, counts map[[3]string]int, dropped map[[2]string]int) (Record, error) {
	if bi.Kind != "" && bi.Kind != "issue" {
		return Record{}, fmt.Errorf("a %s record, not an issue; run bd export without --all", s.shown(bi.Kind))
	}
	if err := s.scanBeads(bi); err != nil {
		return Record{}, err
	}
	status, ok := beadsStatuses[bi.Status]
	if !ok {
		id := s.shown(bi.ID)
		if id == "(not shown)" {
			id = "<id>"
		}
		return Record{}, fmt.Errorf("Beads status %s has no native equivalent; change it with bd update %s --status open (or in_progress, blocked, deferred or closed, which Mola maps)", s.shown(bi.Status), id)
	}
	switch {
	case bi.Status == "deferred" && bi.DeferUntil != "":
		// Beads wakes it at the date, as an open ticket with a defer date
		// waits natively.
		status = StatusOpen
	case status == StatusInProgress && bi.Assignee == "":
		// Natively a ticket in progress always has an assignee; hold it
		// until the operator reopens it.
		status = StatusDeferred
	}
	typ := bi.Type
	if !slices.Contains(Types, typ) {
		if defaultType == "" {
			return Record{}, fmt.Errorf("unknown ticket type %s; pass -default-type task (or another of %v) to import it as that", s.shown(typ), Types)
		}
		typ = defaultType
	}
	t := Ticket{ID: bi.ID, Title: bi.Title, Description: bi.Description, Acceptance: bi.Acceptance,
		Type: typ, Priority: 2, Status: status, Assignee: bi.Assignee, CreatedBy: bi.CreatedBy,
		Labels: []string{}, Links: []Link{}}
	if bi.Priority != nil {
		t.Priority = *bi.Priority
	}
	if t.CreatedBy == "" {
		t.CreatedBy = Operator.String()
	}
	var err error
	if t.CreatedAt, err = s.beadsTime("created_at", bi.CreatedAt); err != nil {
		return Record{}, err
	}
	t.UpdatedAt = t.CreatedAt
	if bi.UpdatedAt != "" {
		if t.UpdatedAt, err = s.beadsTime("updated_at", bi.UpdatedAt); err != nil {
			return Record{}, err
		}
		// A clock that went back mustn't stop the move.
		t.UpdatedAt = max(t.UpdatedAt, t.CreatedAt)
	}
	if bi.DeferUntil != "" {
		if t.DeferUntil, err = s.beadsTime("defer_until", bi.DeferUntil); err != nil {
			return Record{}, err
		}
	}
	if status == StatusClosed {
		t.ClosedAt = t.UpdatedAt
		if bi.ClosedAt != "" {
			if t.ClosedAt, err = s.beadsTime("closed_at", bi.ClosedAt); err != nil {
				return Record{}, err
			}
		}
	}
	for _, l := range bi.Labels {
		if !slices.Contains(t.Labels, l) {
			t.Labels = append(t.Labels, l)
		}
	}
	var linkCounts [][3]string
	for _, d := range bi.Dependencies {
		if d.IssueID != bi.ID {
			return Record{}, fmt.Errorf("a dependency belongs to %s, not to this ticket", s.shown(d.IssueID))
		}
		if !exported[d.DependsOn] {
			dropped[[2]string{s.shown(d.Type), s.shown(d.DependsOn)}]++
			continue
		}
		l := Link{beadsLink(d.Type), d.DependsOn}
		if !slices.Contains(t.Links, l) {
			t.Links = append(t.Links, l)
			linkCounts = append(linkCounts, [3]string{"link", s.shown(d.Type), l.Kind})
		}
	}
	sortTicket(&t)

	create := map[string]any{"title": t.Title, "description": t.Description, "acceptance": t.Acceptance,
		"type": t.Type, "priority": t.Priority, "labels": t.Labels, "links": t.Links,
		"status": t.Status, "imported_from": "beads"}
	for k, v := range map[string]string{"assignee": t.Assignee, "defer_until": t.DeferUntil, "closed_at": t.ClosedAt} {
		if v != "" {
			create[k] = v
		}
	}
	if err := s.recordApproval(ctx, &t, create); err != nil {
		return Record{}, err
	}
	r := Record{Ticket: t}
	add := func(at, actor, kind string, data map[string]any) error {
		b, err := json.Marshal(data)
		r.Events = append(r.Events, Entry{int64(len(r.Events) + 1), at, actor, kind, b})
		return err
	}
	type pending struct{ from, at, actor, text string }
	var notes []pending
	note := func(from, at, actor, text string) {
		if text == "" {
			return
		}
		if actor == "" {
			actor = beadsActor
		}
		notes = append(notes, pending{from, at, actor, text})
	}
	if bi.Design != "" {
		note("design", t.CreatedAt, "", "Design:\n"+bi.Design)
	}
	for i, c := range bi.Comments {
		at := t.UpdatedAt
		if c.CreatedAt != "" {
			if at, err = s.beadsTime(fmt.Sprintf("comment %d created_at", i+1), c.CreatedAt); err != nil {
				return Record{}, err
			}
		}
		note("comments", at, c.Author, c.Text)
	}
	note("notes", t.UpdatedAt, "", bi.Notes)
	if status == StatusClosed && bi.CloseReason != "" && bi.CloseReason != beadsDefaultCloseReason {
		note("close_reason", t.ClosedAt, "", "Closed: "+bi.CloseReason)
	}
	// In time order, so show reads as it happened; times compare as text.
	slices.SortStableFunc(notes, func(a, b pending) int { return cmp.Compare(a.at, b.at) })
	if err := add(t.CreatedAt, t.CreatedBy, "create", create); err != nil {
		return Record{}, err
	}
	for _, n := range notes {
		if err := add(n.at, n.actor, "note", map[string]any{"note": n.text}); err != nil {
			return Record{}, err
		}
		counts[[3]string{"note", n.from, "note"}]++
	}
	r.Revision = int64(len(r.Events))

	counts[[3]string{"status", bi.Status, status}]++
	counts[[3]string{"type", s.shown(bi.Type), typ}]++
	for _, k := range linkCounts {
		counts[k]++
	}
	return r, nil
}

// beadsTime is a Beads RFC 3339 time in the store's layout, in UTC and to
// the second.
func (s *Store) beadsTime(name, v string) (string, error) {
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return "", fmt.Errorf("%s %s isn't an RFC 3339 time", name, s.shown(v))
	}
	return t.UTC().Format(layout), nil
}

// scanBeads checks every text field under its Beads name, so the operator
// can find it with bd.
func (s *Store) scanBeads(bi beadsIssue) error {
	if f := s.secrets.First(bi.ID); f != nil {
		return fmt.Errorf("the ticket ID looks like a secret (%s)", f.Kind)
	}
	fields := []struct{ name, text string }{
		{"title", bi.Title}, {"description", bi.Description}, {"design", bi.Design},
		{"acceptance_criteria", bi.Acceptance}, {"notes", bi.Notes}, {"assignee", bi.Assignee},
		{"created_by", bi.CreatedBy}, {"close_reason", bi.CloseReason},
	}
	for _, l := range bi.Labels {
		fields = append(fields, struct{ name, text string }{"a label", l})
	}
	for i, c := range bi.Comments {
		fields = append(fields, struct{ name, text string }{fmt.Sprintf("comment %d", i+1), c.Text},
			struct{ name, text string }{fmt.Sprintf("comment %d author", i+1), c.Author})
	}
	for _, d := range bi.Dependencies {
		fields = append(fields, struct{ name, text string }{"a dependency", d.DependsOn})
	}
	for _, f := range fields {
		if err := s.scanField(f.name, f.text); err != nil {
			return err
		}
	}
	return nil
}
