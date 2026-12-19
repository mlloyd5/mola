package ticketdb

import (
	"bytes"
	"cmp"
	"encoding/json"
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
}

// FromBeads turns bd export output into records: blocked becomes deferred,
// blocks waits_for, parent-child parent, discovered-from discovered_from and
// any other dependency related. A type the store lacks is refused unless
// defaultType is given. Notes become one note event and each comment
// another; design text and a close reason other than bd's default become
// notes too. Every text field is scanned, and the error names the ticket and
// the Beads field, never the value.
func FromBeads(o Options, export []byte, defaultType string) ([]Record, BeadsSummary, error) {
	s, err := settings(o)
	if err != nil {
		return nil, BeadsSummary{}, err
	}
	if defaultType != "" && !slices.Contains(Types, defaultType) {
		return nil, BeadsSummary{}, fmt.Errorf("unknown default type %s (want one of %v)", s.shown(defaultType), Types)
	}
	sum := BeadsSummary{NotImported: map[string]int{}}
	counts := map[[3]string]int{}
	var recs []Record
	err = eachLine(bytes.NewReader(export), func(line int, b []byte) error {
		var fields map[string]json.RawMessage
		var bi beadsIssue
		if err := json.Unmarshal(b, &fields); err != nil {
			return err
		}
		if err := json.Unmarshal(b, &bi); err != nil {
			return err
		}
		for k := range fields {
			if !slices.Contains(beadsKept, k) && !slices.Contains(beadsIgnored, k) {
				sum.NotImported[s.shown(k)]++
			}
		}
		r, err := s.fromBeads(bi, defaultType, counts)
		r.line = line
		if err != nil {
			return s.atBeads(bi.ID, err)
		}
		recs = append(recs, r)
		sum.Events += len(r.Events)
		return nil
	})
	if err != nil {
		return nil, BeadsSummary{}, err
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
	return recs, sum, nil
}

// atBeads names the ticket when that is safe; eachLine adds the line.
func (s *Store) atBeads(id string, err error) error {
	if shown := s.shown(id); shown != "(not shown)" {
		return fmt.Errorf("ticket %s: %w", shown, err)
	}
	return err
}

var beadsStatuses = map[string]string{
	"open": StatusOpen, "in_progress": StatusInProgress, "blocked": StatusDeferred,
	"deferred": StatusDeferred, "closed": StatusClosed,
}

func beadsLink(kind string) string {
	switch kind {
	case "blocks":
		return WaitsFor
	case "parent-child":
		return Parent
	case "discovered-from":
		return DiscoveredFrom
	}
	return Related
}

func (s *Store) fromBeads(bi beadsIssue, defaultType string, counts map[[3]string]int) (Record, error) {
	if bi.Kind != "" && bi.Kind != "issue" {
		return Record{}, fmt.Errorf("a %s record, not an issue; run bd export without --all", s.shown(bi.Kind))
	}
	if err := s.scanBeads(bi); err != nil {
		return Record{}, err
	}
	status, ok := beadsStatuses[bi.Status]
	if !ok {
		return Record{}, fmt.Errorf("Beads status %s has no native equivalent (Mola maps open, in_progress, blocked, deferred and closed)", s.shown(bi.Status))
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
	r := Record{Ticket: t}
	add := func(at, actor, kind string, data map[string]any) error {
		b, err := json.Marshal(data)
		r.Events = append(r.Events, Entry{int64(len(r.Events) + 1), at, actor, kind, b})
		return err
	}
	note := func(from, at, actor, text string) error {
		if text == "" {
			return nil
		}
		counts[[3]string{"note", from, "note"}]++
		if actor == "" {
			actor = beadsActor
		}
		return add(at, actor, "note", map[string]any{"note": text})
	}
	if err := add(t.CreatedAt, t.CreatedBy, "create", create); err != nil {
		return Record{}, err
	}
	if bi.Design != "" {
		if err := note("design", t.CreatedAt, "", "Design:\n"+bi.Design); err != nil {
			return Record{}, err
		}
	}
	for i, c := range bi.Comments {
		at := t.UpdatedAt
		if c.CreatedAt != "" {
			if at, err = s.beadsTime(fmt.Sprintf("comment %d created_at", i+1), c.CreatedAt); err != nil {
				return Record{}, err
			}
		}
		if err := note("comments", at, c.Author, c.Text); err != nil {
			return Record{}, err
		}
	}
	if err := note("notes", t.UpdatedAt, "", bi.Notes); err != nil {
		return Record{}, err
	}
	if status == StatusClosed && bi.CloseReason != "" && bi.CloseReason != beadsDefaultCloseReason {
		if err := note("close_reason", t.ClosedAt, "", "Closed: "+bi.CloseReason); err != nil {
			return Record{}, err
		}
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
		return fmt.Errorf("the ticket ID looks like a secret (%s); nothing was written", f.Kind)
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
