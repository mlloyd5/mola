// Package ticket decides which flow each ticket belongs to and carries out the
// operator's decisions about tickets. It reads and writes tickets through a
// Source; claiming and noting tickets stay in flow steps.
package ticket

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/event"
)

// Ticket is what routing, the trigger and the dashboard read of a ticket.
type Ticket struct {
	ID          string
	Title       string
	Description string
	Acceptance  string
	Type        string
	Priority    int
	Labels      []string
	Status      string
	Assignee    string
	Revision    string
	// Council is the council's verdict: the fields it agreed on. It is nil
	// until the council has judged this text (see Judge).
	Council map[string]string
}

// Verdicts looks up a verdict by CouncilKey.
type Verdicts func(ctx context.Context, key string) (verdict map[string]string, ok bool, err error)

// CouncilKey names what the council judged: the ticket's text and the
// council's own definition, not the revision, which approval, claims and
// notes also move.
func CouncilKey(p *config.Project, t Ticket) string {
	c := p.Tickets.Council
	b, _ := json.Marshal([]any{t.Title, t.Description, t.Acceptance, t.Type, t.Priority, c, p.Flows[c.Flow]})
	return fmt.Sprintf("%s@%x", t.ID, sha256.Sum256(b))
}

func Judge(ctx context.Context, p *config.Project, verdicts Verdicts, ts []Ticket) error {
	if p.Tickets.Council == nil || verdicts == nil {
		return nil
	}
	for i := range ts {
		v, ok, err := verdicts(ctx, CouncilKey(p, ts[i]))
		if err != nil {
			return err
		}
		ts[i].Council = nil
		if ok {
			ts[i].Council = v
		}
	}
	return nil
}

// Source is where a project's tickets live. It carries only what routing, the
// ticket trigger and the dashboard need. The server shares one source between
// its ticket flows, so it must be safe for concurrent use.
type Source interface {
	// List returns tickets in any of the given statuses, or every ticket
	// with none. A status the source doesn't have matches nothing.
	List(ctx context.Context, statuses ...string) ([]Ticket, error)
	// Ready lists unassigned tickets with no open blockers.
	Ready(ctx context.Context) ([]Ticket, error)
	// Show returns one ticket. List, Ready and Show all set its Revision.
	Show(ctx context.Context, id string) (Ticket, error)

	AddLabel(ctx context.Context, id, label string, g Guard) error
	RemoveLabel(ctx context.Context, id, label string, g Guard) error
	Update(ctx context.Context, id string, g Guard, c Change) error

	// EventID identifies one version of t in the inbox. It must stay the
	// same for an unchanged ticket across releases, or every ticket already
	// seen runs again. It is called with tickets from List and Ready as well
	// as Show. Every change to a ticket, labels included, must change it.
	EventID(t Ticket) string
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
	council := map[string]any{}
	for k, v := range t.Council {
		council[k] = v
	}
	return event.Event{ID: id, Data: map[string]any{
		"id": id, config.TicketField: t.ID, "title": t.Title,
		"description": t.Description, "acceptance": t.Acceptance, "type": t.Type,
		"priority": t.Priority, "labels": labels, "route": d.Rule, "council": council,
	}}
}

// States of a ticket with respect to routing.
const (
	Routed     = "routed"     // a flow will pick it up
	Unapproved = "unapproved" // needs the approval label
	Waiting    = "waiting"    // assigned, blocked or deferred
	Unrouted   = "unrouted"   // no rule matches
	Triaging   = "triaging"   // a rule needs the council's verdict first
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
		miss := r.Match.Check(t.Type, t.Labels, t.Priority, t.Council)
		if miss == config.CouncilPending {
			// Later rules must not take a ticket this one may still claim.
			d = Decision{State: Triaging, Rule: i + 1, Why: fmt.Sprintf("rule %d is %s", i+1, config.CouncilPending)}
			break
		}
		if miss == "" {
			d = Decision{State: Routed, Flow: r.Flow, Rule: i + 1, Why: fmt.Sprintf("rule %d: %s", i+1, r.Match)}
			break
		}
	}
	switch {
	case d.State == Unrouted, d.State == Triaging:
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
// reads as they saw it. The event ID moves with every change, labels, type
// and priority included, so an unchanged ticket still has the route the
// operator saw, and the label is guarded by the revision read here.
func Approve(ctx context.Context, src Source, p *config.Project, verdicts Verdicts, t Ticket, seen Decision) error {
	now, err := unchanged(ctx, src, t)
	if err != nil {
		return err
	}
	ts := []Ticket{now}
	if err := Judge(ctx, p, verdicts, ts); err != nil {
		return err
	}
	if d := Decide(p, ts[0], true); d.Flow != seen.Flow || d.Rule != seen.Rule {
		return fmt.Errorf("%s is now routed by %s; check it again", t.ID, d.Why)
	}
	return src.AddLabel(ctx, t.ID, p.Tickets.ApproveLabel, Guard{Revision: now.Revision})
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

// Close closes a ticket the operator decided not to do, provided it still
// reads as they saw it. note, already checked for secrets, goes in its notes.
func Close(ctx context.Context, src Source, t Ticket, note string) error {
	now, err := unchanged(ctx, src, t)
	if err != nil {
		return err
	}
	closed := "closed"
	return src.Update(ctx, t.ID, Guard{Revision: now.Revision, Status: &t.Status, Assignee: &t.Assignee},
		Change{Status: &closed, Note: note})
}

var validID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// ValidID reports whether id is a ticket ID Mola accepts from an import,
// native or from Beads: letters, digits, '.', '_' and '-', starting with a
// letter or digit, so it is one shell word that can't be read as a flag.
func ValidID(id string) bool { return validID.MatchString(id) }
