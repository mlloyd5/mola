package ticketdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/mlloyd5/mola/internal/ticket"
)

// A run may claim one approved ticket, note and release the ticket assigned to it,
// create tickets, and link from its claimed ticket or tickets it created. A run
// of the council's flow may do none of that.
// Everything else is the operator's, and the little of it that the owner's
// settings can allow is done by Settings. These rules prevent accidents; they
// are not a security boundary.

func operatorOnly(by Actor, what string) error {
	if by.Run != "" {
		return fmt.Errorf("a run can't %s tickets; the operator does that", what)
	}
	if by.settings && !slices.Contains([]string{"label", "close", "advance", "release"}, what) {
		return fmt.Errorf("no setting can %s tickets; the operator does that", what)
	}
	return nil
}

// notCouncil refuses a run of the council's flow. The council judges tickets
// nobody has approved, and is run on every new one: if it filed tickets it
// could go on without end, and if it claimed the one it judges, the flow the
// ticket goes to would never get it.
func (s *Store) notCouncil(ctx context.Context, by Actor, what string) error {
	if by.Run == "" {
		return nil
	}
	council, err := s.council(ctx, by.Run)
	if err == nil && council {
		err = fmt.Errorf("the council can't %s tickets; it only votes on the one it is given", what)
	}
	return err
}

// holds reports whether t is the ticket claimed by the run by.
func holds(by Actor, t *Ticket) bool {
	return t.Status == StatusInProgress && t.Assignee == by.String()
}

// Types and Statuses are the values the schema allows.
var (
	Types    = []string{"bug", "feature", "task", "chore", "epic"}
	Statuses = []string{StatusOpen, StatusInProgress, StatusDeferred, StatusClosed}
)

func (s *Store) checkFields(t Ticket) error {
	if t.Title == "" {
		return errors.New("a ticket needs a title")
	}
	// Titles are event fields, table cells and one-line headings.
	if strings.ContainsFunc(t.Title, unsafeInLine) {
		return errors.New("a title must be one line without control characters")
	}
	if !slices.Contains(Types, t.Type) {
		return fmt.Errorf("unknown ticket type %s (want one of %v)", s.shown(t.Type), Types)
	}
	if t.Priority < 0 || t.Priority > 4 {
		return fmt.Errorf("priority %d is outside 0 to 4", t.Priority)
	}
	return nil
}

// unsafeInLine reports control characters, line and paragraph separators,
// and the bidi controls that reorder what follows them on screen.
func unsafeInLine(r rune) bool {
	return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
		r >= '\u202a' && r <= '\u202e' || r >= '\u2066' && r <= '\u2069'
}

// DefaultPriority is a new ticket's priority unless it says otherwise.
const DefaultPriority = 2

// New is a ticket to create.
type New struct {
	Title, Description, Acceptance string
	Type                           string // default "task"
	Priority                       *int   // default 2
	Labels                         []string
	Links                          []Link   // the new ticket's own links
	Blocks                         []string // tickets that will wait for the new one
}

// CheckNew reports what Create would refuse about n before it opens a
// store, except tickets that don't exist, so a refused first ticket creates
// no tickets.db.
func CheckNew(o Options, by Actor, n New) error {
	s, err := settings(o)
	if err == nil {
		_, err = s.prepare(by, n)
	}
	return err
}

// prepare checks n against the rules that need no reads and returns the
// ticket to insert.
func (s *Store) prepare(by Actor, n New) (Ticket, error) {
	t := Ticket{Title: n.Title, Description: n.Description, Acceptance: n.Acceptance, Type: n.Type, Priority: DefaultPriority}
	if t.Type == "" {
		t.Type = "task"
	}
	if n.Priority != nil {
		t.Priority = *n.Priority
	}
	if err := s.checkFields(t); err != nil {
		return Ticket{}, err
	}
	t.Labels, t.Links = []string{}, []Link{}
	for _, l := range n.Labels {
		if l == "" {
			return Ticket{}, errors.New("a label can't be empty")
		}
		if by.Run != "" && l == s.approveLabel {
			return Ticket{}, fmt.Errorf("a run can't approve tickets; the operator adds %q", l)
		}
		if !slices.Contains(t.Labels, l) {
			t.Labels = append(t.Labels, l)
		}
	}
	for _, l := range n.Links {
		if err := s.checkLinkKind(by, l.Kind); err != nil {
			return Ticket{}, err
		}
		if !slices.Contains(t.Links, l) {
			t.Links = append(t.Links, l)
		}
	}
	return t, s.scan(append([]string{by.Run, t.Title, t.Description, t.Acceptance}, t.Labels...)...)
}

// Create stores a new ticket. A run's ticket can't carry the approval label,
// and without a discovered_from link it gets one to the run's claimed ticket.
// Each of n.Blocks is linked to wait for it in the same transaction, as Link
// would, so a missing or refused one creates nothing.
func (s *Store) Create(ctx context.Context, by Actor, n New) (Ticket, error) {
	if err := s.notCouncil(ctx, by, "file"); err != nil {
		return Ticket{}, err
	}
	t, err := s.prepare(by, n)
	if err != nil {
		return Ticket{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Ticket{}, dbError(err)
	}
	defer tx.Rollback()
	if t, err = s.create(ctx, tx, by, t, n.Blocks); err != nil {
		return Ticket{}, err
	}
	return t, tx.Commit()
}

// create inserts t, which prepare returned, inside the caller's transaction.
func (s *Store) create(ctx context.Context, tx *sql.Tx, by Actor, t Ticket, blocks []string) (Ticket, error) {
	if by.Run != "" && !slices.ContainsFunc(t.Links, func(l Link) bool { return l.Kind == DiscoveredFrom }) {
		var from string
		err := tx.QueryRowContext(ctx, `SELECT id FROM tickets WHERE status = 'in_progress' AND assignee = ? ORDER BY id LIMIT 1`, by.String()).Scan(&from)
		if err == nil {
			t.Links = append(t.Links, Link{DiscoveredFrom, from})
		} else if !errors.Is(err, sql.ErrNoRows) {
			return Ticket{}, err
		}
	}
	for _, l := range t.Links {
		if err := s.exists(ctx, tx, l.Other); err != nil {
			return Ticket{}, err
		}
	}
	t, err := s.insert(ctx, tx, t, by)
	if err != nil {
		return Ticket{}, err
	}
	for _, other := range slices.Compact(slices.Sorted(slices.Values(blocks))) {
		if _, err := s.changeIn(ctx, tx, other, ticket.Guard{}, by, "link", s.link(ctx, by, other, WaitsFor, t.ID)); err != nil {
			return Ticket{}, err
		}
	}
	return t, nil
}

func (s *Store) exists(ctx context.Context, q querier, id string) error {
	var ok bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tickets WHERE id = ?)`, id).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return s.noTicket(id)
	}
	return nil
}

// Claim assigns a ready, approved ticket at revision rev to the run by.
// Someone else's claim, an edit or a blocker reopening since rev returns
// ticket.ErrChanged.
// A run claims at most one ticket, and none while it is the assignee of a
// ticket in progress, which an import can bring without a claim event.
func (s *Store) Claim(ctx context.Context, by Actor, id, rev string) (Ticket, error) {
	if by.Run == "" {
		return Ticket{}, errors.New("only a run claims tickets (MOLA_RUN_ID is not set)")
	}
	if rev == "" {
		return Ticket{}, errors.New("a claim needs the revision the run was started for")
	}
	if err := s.notCouncil(ctx, by, "claim"); err != nil {
		return Ticket{}, err
	}
	return s.change(ctx, id, ticket.Guard{Revision: rev}, by, "claim", nil, func(tx *sql.Tx, t *Ticket) (map[string]any, error) {
		var claimed, ready bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ticket_events WHERE actor = ? AND kind = 'claim')
				OR EXISTS(SELECT 1 FROM tickets WHERE assignee = ? AND status = 'in_progress'),
			EXISTS(SELECT 1 FROM ready_tickets WHERE id = ?)`, by.String(), by.String(), id).Scan(&claimed, &ready)
		if err != nil {
			return nil, err
		}
		if claimed {
			return nil, fmt.Errorf("run %s has already claimed a ticket", by.Run)
		}
		if !ready {
			return nil, ticket.ErrChanged
		}
		// A run whose event names no ticket picks one itself, and must not
		// start work the operator hasn't read.
		if !slices.Contains(t.Labels, s.approveLabel) {
			return nil, fmt.Errorf("%s isn't approved (no label %q)", id, s.approveLabel)
		}
		if err := s.stillApproved(ctx, *t); err != nil {
			return nil, err
		}
		t.Status, t.Assignee = StatusInProgress, by.String()
		return map[string]any{"owner": t.Assignee}, nil
	})
}

// Release returns a ticket in progress to the queue. A run may release only
// its own. The operator may also clear the assignee of an open or deferred
// ticket, which an import (from Beads, say) can bring; its status stays.
func (s *Store) Release(ctx context.Context, by Actor, id string, g ticket.Guard) (Ticket, error) {
	return s.change(ctx, id, g, by, "release", nil, release(by, id, ""))
}

// release is Release's update, with a note unless that is empty.
func release(by Actor, id, note string) update {
	return func(_ *sql.Tx, t *Ticket) (map[string]any, error) {
		if t.Status != StatusInProgress {
			if by.Run != "" || t.Status == StatusClosed || t.Assignee == "" {
				return nil, fmt.Errorf("%s is %s, not in progress", id, t.Status)
			}
			from := t.Assignee
			t.Assignee = ""
			return map[string]any{"from": from}, nil
		}
		if by.Run != "" && !holds(by, t) {
			return nil, fmt.Errorf("run %s can only release its own ticket", by.Run)
		}
		from := t.Assignee
		t.Status, t.Assignee = StatusOpen, ""
		return withNote(map[string]any{"from": from}, note), nil
	}
}

// Note appends text to the ticket's memory. A run may note only its own
// ticket.
func (s *Store) Note(ctx context.Context, by Actor, id, text string) (Ticket, error) {
	if text == "" {
		return Ticket{}, errors.New("a note can't be empty")
	}
	return s.change(ctx, id, ticket.Guard{}, by, "note", []string{text}, func(_ *sql.Tx, t *Ticket) (map[string]any, error) {
		if by.Run != "" && !holds(by, t) {
			return nil, fmt.Errorf("run %s can only note the ticket it claimed", by.Run)
		}
		return map[string]any{"note": text}, nil
	})
}

// CloseTicket closes a ticket, keeping its assignee. A ticket with open parent
// children stays open unless forced.
func (s *Store) CloseTicket(ctx context.Context, by Actor, id string, g ticket.Guard, force bool, note string) (Ticket, error) {
	if err := operatorOnly(by, "close"); err != nil {
		return Ticket{}, err
	}
	return s.change(ctx, id, g, by, "close", []string{note}, closeWith(ctx, force, note))
}

// closeWith is CloseTicket's update.
func closeWith(ctx context.Context, force bool, note string) update {
	return func(tx *sql.Tx, t *Ticket) (map[string]any, error) {
		id := t.ID
		if t.Status == StatusClosed {
			return nil, fmt.Errorf("%s is already closed", id)
		}
		if !force {
			var open int
			err := tx.QueryRowContext(ctx, `SELECT count(*) FROM ticket_links l JOIN tickets c ON c.id = l.ticket_id
				WHERE l.other_id = ? AND l.kind = 'parent' AND c.status <> 'closed'`, id).Scan(&open)
			if err != nil {
				return nil, err
			}
			if open > 0 {
				return nil, &OpenChildrenError{ID: id, Open: open}
			}
		}
		t.Status, t.ClosedAt = StatusClosed, t.UpdatedAt
		return withNote(map[string]any{}, note), nil
	}
}

// OpenChildrenError refuses to close a ticket whose parent children are open.
type OpenChildrenError struct {
	ID   string
	Open int
}

func (e *OpenChildrenError) Error() string {
	if e.Open == 1 {
		return e.ID + " has 1 open child ticket; close it first or force it"
	}
	return fmt.Sprintf("%s has %d open child tickets; close them first or force it", e.ID, e.Open)
}

func withNote(data map[string]any, note string) map[string]any {
	if note != "" {
		data["note"] = note
	}
	return data
}

// Reopen returns a closed or deferred ticket to the queue, unassigned and
// with no defer date. An open one that waits for its date counts as deferred.
func (s *Store) Reopen(ctx context.Context, by Actor, id string, g ticket.Guard) (Ticket, error) {
	if err := operatorOnly(by, "reopen"); err != nil {
		return Ticket{}, err
	}
	return s.change(ctx, id, g, by, "reopen", nil, func(_ *sql.Tx, t *Ticket) (map[string]any, error) {
		waits := t.Status == StatusOpen && t.DeferUntil > now()
		if t.Status != StatusClosed && t.Status != StatusDeferred && !waits {
			return nil, fmt.Errorf("%s is %s, not closed or deferred", id, t.Status)
		}
		t.Status, t.Assignee, t.ClosedAt, t.DeferUntil = StatusOpen, "", "", ""
		return nil, nil
	})
}

// Defer sets an open ticket aside. With until (RFC 3339) it stays open and
// isn't ready before then; without, it is deferred until reopened. Deferring
// to the date it already has writes nothing.
func (s *Store) Defer(ctx context.Context, by Actor, id string, g ticket.Guard, until string) (Ticket, error) {
	if err := operatorOnly(by, "defer"); err != nil {
		return Ticket{}, err
	}
	if until != "" {
		at, err := time.Parse(time.RFC3339, until)
		if err != nil {
			// time's error repeats the argument.
			return Ticket{}, fmt.Errorf("defer until %s: want an RFC 3339 time like 2026-01-02T15:04:05Z", s.shown(until))
		}
		until = at.UTC().Format(layout)
	}
	return s.change(ctx, id, g, by, "defer", nil, func(_ *sql.Tx, t *Ticket) (map[string]any, error) {
		if t.Status != StatusOpen {
			return nil, fmt.Errorf("%s is %s, not open", id, t.Status)
		}
		if until == "" {
			t.Status = StatusDeferred
			return nil, nil
		}
		if until == t.DeferUntil {
			return nil, errNoop
		}
		t.DeferUntil = until
		return map[string]any{"until": until}, nil
	})
}

// Edit is a change to a ticket's fields; nil leaves a field as it is.
type Edit struct {
	Title, Description, Acceptance, Type *string
	Priority                             *int
}

// Edit changes the ticket's fields. An edit that changes nothing writes
// nothing.
func (s *Store) Edit(ctx context.Context, by Actor, id string, g ticket.Guard, e Edit) (Ticket, error) {
	if err := operatorOnly(by, "edit"); err != nil {
		return Ticket{}, err
	}
	return s.change(ctx, id, g, by, "edit", e.text(), s.edit(e))
}

// text is what an edit would store, for the secret scanner.
func (e Edit) text() (text []string) {
	for _, p := range []*string{e.Title, e.Description, e.Acceptance} {
		if p != nil {
			text = append(text, *p)
		}
	}
	return text
}

func (s *Store) edit(e Edit) update {
	return func(_ *sql.Tx, t *Ticket) (map[string]any, error) {
		data := map[string]any{}
		set := func(name string, field *string, v *string) {
			if v != nil && *v != *field {
				*field, data[name] = *v, *v
			}
		}
		set("title", &t.Title, e.Title)
		set("description", &t.Description, e.Description)
		set("acceptance", &t.Acceptance, e.Acceptance)
		set("type", &t.Type, e.Type)
		if e.Priority != nil && *e.Priority != t.Priority {
			t.Priority, data["priority"] = *e.Priority, *e.Priority
		}
		if len(data) == 0 {
			return nil, errNoop
		}
		return data, s.checkFields(*t)
	}
}

// AddLabel labels a ticket. Labeling it again writes nothing, except that the
// approval label approves the ticket for the flow it goes to now.
func (s *Store) AddLabel(ctx context.Context, by Actor, id, label string, g ticket.Guard) (Ticket, error) {
	return s.addLabel(ctx, by, id, label, g, s.flowNow)
}

// Approve adds the approval label for flow, which the operator saw.
func (s *Store) Approve(ctx context.Context, by Actor, id, flow string, g ticket.Guard) (Ticket, error) {
	return s.addLabel(ctx, by, id, s.approveLabel, g, func(context.Context, Ticket) (string, error) { return flow, nil })
}

// addLabel records with the approval label the flow that flow gives. The
// ticket's history has no kind of its own for this, and needs none: the
// label event that approves a ticket is the approval.
func (s *Store) addLabel(ctx context.Context, by Actor, id, label string, g ticket.Guard, flow func(context.Context, Ticket) (string, error)) (Ticket, error) {
	if err := operatorOnly(by, "label"); err != nil {
		return Ticket{}, err
	}
	if label == "" {
		return Ticket{}, errors.New("a label can't be empty")
	}
	if by.settings && label != s.approveLabel {
		return Ticket{}, errors.New("a setting can only approve tickets, not add other labels")
	}
	return s.change(ctx, id, g, by, "label", []string{label}, s.label(ctx, by, label, flow))
}

// label is addLabel's update. The operator's approval replaces one by the
// settings, which counts only as long as they say so.
func (s *Store) label(ctx context.Context, by Actor, label string, flow func(context.Context, Ticket) (string, error)) update {
	return func(_ *sql.Tx, t *Ticket) (map[string]any, error) {
		data, had := map[string]any{"label": label}, slices.Contains(t.Labels, label)
		if label == s.approveLabel {
			to, err := flow(ctx, *t)
			if err != nil {
				return nil, err
			}
			had = had && to == t.ApprovedFlow && (by.settings || t.ApprovedBy != Settings.String())
			t.ApprovedFlow, t.ApprovedBy, data[approvedFlow] = to, by.String(), to
		}
		if had {
			return nil, errNoop
		}
		if !slices.Contains(t.Labels, label) {
			t.Labels = append(t.Labels, label)
		}
		return data, nil
	}
}

// approvedFlow is the key in an event's data that holds the flow an approval
// was for. The columns query reads it.
const approvedFlow = "approved_flow"

// flowNow is where t goes, or "" if no rule takes it yet.
func (s *Store) flowNow(ctx context.Context, t Ticket) (string, error) {
	d, err := s.decide(ctx, t.Common())
	return d.Flow, err
}

// recordApproval adds the flow to a create event's data when the ticket is
// created approved.
func (s *Store) recordApproval(ctx context.Context, t *Ticket, data map[string]any) (err error) {
	if slices.Contains(t.Labels, s.approveLabel) {
		t.ApprovedFlow, err = s.flowNow(ctx, *t)
		data[approvedFlow], t.ApprovedBy = t.ApprovedFlow, t.CreatedBy
	}
	return err
}

// stillApproved refuses an approved ticket that goes to another flow than the
// one it was approved for, that only the settings approved and no longer do, or
// that the council is still to judge. The trigger checks this too; this covers
// runs that pick a ticket themselves, and a verdict that changed since the run
// was queued.
func (s *Store) stillApproved(ctx context.Context, t Ticket) error {
	d, err := s.decide(ctx, t.Common())
	switch {
	case err != nil:
		return err
	case d.State == ticket.Triaging:
		return fmt.Errorf("%s has no route yet: %s", t.ID, d.Why)
	case d.Flow == t.ApprovedFlow && t.ApprovedBy == Settings.String() && d.State == ticket.Unapproved:
		return fmt.Errorf("%s isn't approved any more: %s", t.ID, d.Why)
	case d.Flow == t.ApprovedFlow:
		return nil
	case d.Flow == "":
		return fmt.Errorf("%s was approved to run %s, but no route takes it now; the operator approves it again", t.ID, t.ApprovedFlow)
	}
	return fmt.Errorf("%s isn't approved to run %s, where it goes now; the operator approves it again", t.ID, d.Flow)
}

// RemoveLabel removes a label. Removing one that isn't there writes nothing.
func (s *Store) RemoveLabel(ctx context.Context, by Actor, id, label string, g ticket.Guard) (Ticket, error) {
	if err := operatorOnly(by, "unlabel"); err != nil {
		return Ticket{}, err
	}
	return s.change(ctx, id, g, by, "unlabel", nil, unlabel(label))
}

func unlabel(label string) update {
	return func(_ *sql.Tx, t *Ticket) (map[string]any, error) {
		i := slices.Index(t.Labels, label)
		if i < 0 {
			return nil, errNoop
		}
		t.Labels = slices.Delete(t.Labels, i, i+1)
		return map[string]any{"label": label}, nil
	}
}

var kinds = []string{WaitsFor, Parent, DiscoveredFrom, Related}

func (s *Store) checkLinkKind(by Actor, kind string) error {
	if !slices.Contains(kinds, kind) {
		return fmt.Errorf("unknown link kind %s (want one of %v)", s.shown(kind), kinds)
	}
	if by.Run != "" && kind == Parent {
		return errors.New("a run can't add parent links")
	}
	return nil
}

// Link adds (id, other, kind). The link belongs to id: only id's revision
// moves. A run may link only from its claimed ticket or one it created. A
// waits_for or parent link that would close a cycle is refused.
func (s *Store) Link(ctx context.Context, by Actor, id, kind, other string, g ticket.Guard) (Ticket, error) {
	if err := s.checkLinkKind(by, kind); err != nil {
		return Ticket{}, err
	}
	if id == other {
		return Ticket{}, errors.New("a ticket can't link to itself")
	}
	return s.change(ctx, id, g, by, "link", nil, s.link(ctx, by, id, kind, other))
}

// link is Link's update once the kind and the two IDs are checked.
func (s *Store) link(ctx context.Context, by Actor, id, kind, other string) update {
	l := Link{kind, other}
	return func(tx *sql.Tx, t *Ticket) (map[string]any, error) {
		if by.Run != "" && !holds(by, t) && t.CreatedBy != by.String() {
			return nil, fmt.Errorf("run %s can only link from its claimed ticket or tickets it created", by.Run)
		}
		if err := s.exists(ctx, tx, other); err != nil {
			return nil, err
		}
		if slices.Contains(t.Links, l) {
			return nil, errNoop
		}
		if kind == WaitsFor || kind == Parent {
			if err := noCycle(ctx, tx, id, kind, other); err != nil {
				return nil, err
			}
		}
		t.Links = append(t.Links, l)
		return map[string]any{"kind": kind, "other": other}, nil
	}
}

// noCycle refuses a link from id to other when id is already reachable from
// other through links of that kind. Tickets that wait for each other can never
// start, and ones that are each other's parent can only be closed by force.
func noCycle(ctx context.Context, tx *sql.Tx, id, kind, other string) error {
	var cycle bool
	err := tx.QueryRowContext(ctx, `WITH RECURSIVE up(id) AS (
		SELECT ?
		UNION
		SELECT l.other_id FROM ticket_links l JOIN up ON l.ticket_id = up.id
		WHERE l.kind = ?)
		SELECT EXISTS(SELECT 1 FROM up WHERE id = ?)`, other, kind, id).Scan(&cycle)
	if err != nil {
		return err
	}
	if cycle && kind == Parent {
		return fmt.Errorf("%s is already part of %s, so %s can't be part of it", other, id, id)
	}
	if cycle {
		return fmt.Errorf("%s already waits for %s, so %s can't wait for it", other, id, id)
	}
	return nil
}

// Unlink removes (id, other, kind). Removing a link that isn't there writes
// nothing.
func (s *Store) Unlink(ctx context.Context, by Actor, id, kind, other string, g ticket.Guard) (Ticket, error) {
	if err := operatorOnly(by, "unlink"); err != nil {
		return Ticket{}, err
	}
	return s.change(ctx, id, g, by, "unlink", nil, unlink(Link{kind, other}))
}

func unlink(l Link) update {
	return func(_ *sql.Tx, t *Ticket) (map[string]any, error) {
		i := slices.Index(t.Links, l)
		if i < 0 {
			return nil, errNoop
		}
		t.Links = slices.Delete(t.Links, i, i+1)
		return map[string]any{"kind": l.Kind, "other": l.Other}, nil
	}
}

// Skip is a ticket CloseFiled left open, and why.
type Skip struct {
	ID  string
	Err error // ticket.ErrChanged or *OpenChildrenError
}

// CloseFiled closes the tickets the operator was shown, normally from
// FiledBy, each as its own change guarded by the revision shown and an empty
// assignee, so what is closed is exactly what was confirmed. A ticket
// claimed or changed since, or with open children, is skipped; any other
// error stops it. It returns the IDs it closed and the tickets it skipped.
func (s *Store) CloseFiled(ctx context.Context, by Actor, shown []Ticket, note string) (closed []string, skipped []Skip, err error) {
	if err := operatorOnly(by, "close"); err != nil {
		return nil, nil, err
	}
	none := ""
	for _, t := range shown {
		g := ticket.Guard{Revision: strconv.FormatInt(t.Revision, 10), Assignee: &none}
		_, err := s.CloseTicket(ctx, by, t.ID, g, false, note)
		var children *OpenChildrenError
		switch {
		case errors.Is(err, ticket.ErrChanged) || errors.As(err, &children):
			skipped = append(skipped, Skip{t.ID, err})
		case err != nil:
			return closed, skipped, err
		default:
			closed = append(closed, t.ID)
		}
	}
	return closed, skipped, nil
}
