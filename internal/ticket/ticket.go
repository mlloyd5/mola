// Package ticket decides which flow each ticket belongs to and carries out the
// operator's decisions about tickets. It reads and writes tickets through a
// Source; claiming and noting tickets stay in flow steps.
package ticket

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/event"
)

type Ticket struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Acceptance  string   `json:"acceptance_criteria"`
	Type        string   `json:"issue_type"`
	Priority    int      `json:"priority"`
	Labels      []string `json:"labels"`
	Status      string   `json:"status"`
	Assignee    string   `json:"assignee"`
	UpdatedAt   string   `json:"updated_at"`
	Revision    string   `json:"revision"` // only set by Show
}

// Source is where a project's tickets live. It carries only what routing, the
// ticket trigger and the dashboard need. The server shares one source between
// its ticket flows, so it must be safe for concurrent use.
type Source interface {
	// List returns tickets in any of the given statuses. A status the source
	// doesn't have matches nothing. With no statuses the native store returns
	// every ticket; Beads is passed an empty --status and may not.
	List(ctx context.Context, statuses ...string) ([]Ticket, error)
	// Ready lists unassigned tickets with no open blockers.
	Ready(ctx context.Context) ([]Ticket, error)
	// Show returns one ticket and always sets its Revision. List and Ready
	// may leave it empty only if EventID doesn't use it.
	Show(ctx context.Context, id string) (Ticket, error)

	AddLabel(ctx context.Context, id, label string, g Guard) error
	RemoveLabel(ctx context.Context, id, label string, g Guard) error
	Update(ctx context.Context, id string, g Guard, c Change) error

	// EventID identifies one version of t in the inbox. It must stay the
	// same for an unchanged ticket across releases, or every ticket already
	// seen runs again. It is called with tickets from List and Ready as well
	// as Show, so it may only use fields all three set.
	EventID(t Ticket) string
	// GuardsLabels reports whether a label change moves the revision. When
	// false, Approve rechecks the ticket and a short race remains, and
	// AddLabel and RemoveLabel refuse a guard that isn't empty.
	GuardsLabels() bool
	// Close releases anything the source holds open.
	Close() error
}

// Guard is what a write requires of the ticket. A write whose guard fails
// returns ErrChanged and changes nothing.
type Guard struct {
	Revision string  // "": any
	Status   *string // nil: any
	Assignee *string // nil: any; a pointer to "" means unassigned
}

func (g Guard) empty() bool { return g.Revision == "" && g.Status == nil && g.Assignee == nil }

// Change is what the operator's decisions need, not a general edit: Release
// sets Status open and Assignee "", and Complete sets Status closed with a
// Note. A source may refuse any other combination.
type Change struct {
	Status   *string // nil: unchanged
	Assignee *string // nil: unchanged; a pointer to "" unassigns
	Note     string  // appended; "" for none
}

// ErrChanged reports that a guarded write found the ticket changed.
var ErrChanged = errors.New("the ticket changed in the meantime; nothing was written")

// Event is the inbox event for t, whose event ID the source gave as id.
func (t Ticket) Event(id string, d Decision) event.Event {
	labels := t.Labels
	if labels == nil {
		labels = []string{}
	}
	return event.Event{ID: id, Data: map[string]any{
		"id": id, config.TicketField: t.ID, "title": t.Title,
		"description": t.Description, "acceptance": t.Acceptance, "type": t.Type,
		"priority": t.Priority, "labels": labels, "route": d.Rule,
	}}
}

// States of a ticket with respect to routing.
const (
	Routed     = "routed"     // a flow will pick it up
	Unapproved = "unapproved" // needs the approval label
	Waiting    = "waiting"    // assigned, blocked or deferred
	Unrouted   = "unrouted"   // no rule matches
)

// Decision explains where a ticket goes. Flow is set whenever a rule matches,
// even if the ticket is not eligible to run yet.
type Decision struct {
	State string `json:"state"`
	Flow  string `json:"flow,omitempty"`
	Rule  int    `json:"rule,omitempty"` // 1-based position in routes
	Why   string `json:"why"`
}

// Decide applies the project's routes to t. ready is the source's own answer
// to whether the ticket is unblocked and unassigned.
func Decide(p *config.Project, t Ticket, ready bool) Decision {
	d := Decision{State: Unrouted, Why: "no route matches"}
	if len(p.Routes) == 0 {
		d.Why = "no routes in mola.yaml"
	}
	for i, r := range p.Routes {
		if r.Match.Check(t.Type, t.Labels, t.Priority) == "" {
			d = Decision{State: Routed, Flow: r.Flow, Rule: i + 1, Why: fmt.Sprintf("rule %d: %s", i+1, r.Match)}
			break
		}
	}
	switch {
	case d.State == Unrouted:
	case t.Status != "" && t.Status != "open":
		d.State, d.Why = Waiting, "status is "+t.Status
	case t.Assignee != "":
		d.State, d.Why = Waiting, "assigned to "+t.Assignee
	case !ready:
		d.State, d.Why = Waiting, "blocked or deferred"
	case !slices.Contains(t.Labels, p.Tickets.ApproveLabel):
		d.State, d.Why = Unapproved, "needs label "+p.Tickets.ApproveLabel
	}
	return d
}

// ClaimPrefix marks a ticket assigned to a Mola run: "mola:<run-id>".
const ClaimPrefix = "mola:"

// The functions below change tickets. Only call them for an explicit operator
// decision; flows make their own changes.

// Approve labels t to run in the flow the operator saw, provided it still
// reads as they saw it. Labels can change the route without changing the
// text, so the route is decided again. A source that can't guard a label by
// revision misses an edit between this check and the write.
func Approve(ctx context.Context, src Source, p *config.Project, t Ticket, seen Decision) error {
	now, err := unchanged(ctx, src, t)
	if err != nil {
		return err
	}
	if d := Decide(p, now, true); d.Flow != seen.Flow || d.Rule != seen.Rule {
		return fmt.Errorf("%s is now routed by %s; check it again", t.ID, d.Why)
	}
	var g Guard
	if src.GuardsLabels() {
		g.Revision = now.Revision
	}
	return src.AddLabel(ctx, t.ID, p.Tickets.ApproveLabel, g)
}

// Hold removes the approval label.
func Hold(ctx context.Context, src Source, label, id string) error {
	return src.RemoveLabel(ctx, id, label, Guard{})
}

// Release returns a claimed ticket to the queue.
func Release(ctx context.Context, src Source, t Ticket) error {
	open, none := "open", ""
	return src.Update(ctx, t.ID, Guard{Status: &t.Status, Assignee: &t.Assignee}, Change{Status: &open, Assignee: &none})
}

// Complete closes a ticket after the operator accepted a run's work, provided
// its requirements are still the ones they judged the work against.
func Complete(ctx context.Context, src Source, t Ticket, runID string) error {
	now, err := unchanged(ctx, src, t)
	if err != nil {
		return err
	}
	closed := "closed"
	return src.Update(ctx, t.ID, Guard{Revision: now.Revision, Status: &t.Status, Assignee: &t.Assignee},
		Change{Status: &closed, Note: "Operator accepted Mola run " + runID})
}

// unchanged reads t again and returns it if it still reads as the operator saw it.
func unchanged(ctx context.Context, src Source, t Ticket) (Ticket, error) {
	now, err := src.Show(ctx, t.ID)
	if err != nil {
		return Ticket{}, err
	}
	if src.EventID(now) != src.EventID(t) || now.Status != t.Status || now.Assignee != t.Assignee {
		return Ticket{}, fmt.Errorf("%s changed since you read it; check it again", t.ID)
	}
	return now, nil
}

var validID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// ValidID reports whether id is a ticket ID Mola accepts from Beads and from
// an import: letters, digits, '.', '_' and '-', starting with a letter or
// digit, so it is one shell word that can't be read as a flag.
func ValidID(id string) bool { return validID.MatchString(id) }
