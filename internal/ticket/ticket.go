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
	"strings"
	"time"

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
	Updated     time.Time // when it last changed
	// Epic is the ticket this one is part of, or "".
	Epic string
	// ApprovedFlow is the flow the operator's approval was for, or "" if
	// there was no route then. It means nothing without the approval label.
	ApprovedFlow string
	// BySettings means that the owner's settings gave that approval, not the
	// operator. It counts only while they still approve the ticket.
	BySettings bool
	// Own means that the operator filed it.
	Own bool
	// Council is what the council made of this text. The zero value is a
	// ticket it hasn't judged (see Judge).
	Council Verdict
}

// Verdict is what the council has said about a ticket.
type Verdict struct {
	// Fields are those the council agreed on: none after a complete split,
	// and nil when there is no verdict.
	Fields map[string]string
	// Note says why there is no verdict yet, when there is a reason.
	Note string
	// Stuck means that Mola won't run the council again by itself.
	Stuck bool
	// Tries is how many runs have given no verdict.
	Tries int
}

// Verdicts looks up a verdict by CouncilKey.
type Verdicts func(ctx context.Context, key string) (Verdict, error)

// CouncilKey names what the council judges: the ticket's text, and the
// council's own definition as config.CouncilHash gives it. It leaves out the
// revision, labels and status, which approval, claims and notes also change,
// so the council isn't paid to judge the same text twice.
func CouncilKey(council string, t Ticket) string {
	b, _ := json.Marshal([]any{council, t.Title, t.Description, t.Acceptance, t.Type, t.Priority})
	return fmt.Sprintf("%s@%x", t.ID, sha256.Sum256(b))
}

// CouncilEvent is what a council flow gets as its event, whose ID is id. It
// holds only what CouncilKey covers, so a verdict can't depend on anything
// that may change without the ticket being judged again.
func (t Ticket) CouncilEvent(id string) event.Event {
	return event.Event{ID: id, Data: map[string]any{
		"id": id, config.TicketField: t.ID, "title": t.Title, "description": t.Description,
		"acceptance": t.Acceptance, "type": t.Type, "priority": t.Priority,
	}}
}

// Judge fills in the council's verdict on each of ts. Without verdicts, the
// rules that need the council hold their tickets.
func Judge(ctx context.Context, p *config.Project, verdicts Verdicts, ts []Ticket) error {
	if p.Tickets.Council == nil || verdicts == nil || len(ts) == 0 {
		return nil
	}
	council, err := p.CouncilHash()
	if err != nil {
		return err
	}
	for i := range ts {
		if ts[i].Council, err = verdicts(ctx, CouncilKey(council, ts[i])); err != nil {
			return err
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

	// Approve adds the approval label and records that it is for flow,
	// also when the label is already there.
	Approve(ctx context.Context, id, flow string, g Guard) error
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
	for k, v := range t.Council.Fields {
		council[k] = v
	}
	return event.Event{ID: id, Data: map[string]any{
		"id": id, config.TicketField: t.ID, "title": t.Title,
		"description": t.Description, "acceptance": t.Acceptance, "type": t.Type,
		"priority": t.Priority, "labels": labels, "route": d.Rule, "council": council,
		// "" for a ticket with none, so a template never prints "<no value>".
		"plan": t.Label(PlanLabel), "check": t.Label(CheckLabel), "stage": t.Label(config.StageLabel), "epic": t.Epic,
	}}
}

// Labels that Mola itself reads and writes, each followed by a value. The
// stage's is config.StageLabel. Agents can put any of them on the tickets they
// file, so a flow must quote the values like any other ticket text.
const (
	PlanLabel  = "plan:"  // the plan file the ticket came from
	TaskLabel  = "task:"  // its key in that plan
	CheckLabel = "check:" // the named check for its result
)

// Label returns what follows prefix in the first of t's labels that has it.
func (t Ticket) Label(prefix string) string {
	for _, l := range t.Labels {
		if v, ok := strings.CutPrefix(l, prefix); ok {
			return v
		}
	}
	return ""
}

// TypeEpic groups the tickets that are part of it, and is never run itself.
const TypeEpic = config.TypeEpic

// States of a ticket with respect to routing.
const (
	Routed     = "routed"     // a flow will pick it up
	Unapproved = "unapproved" // needs approval for this flow
	Waiting    = "waiting"    // assigned, blocked or deferred, or an epic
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
	// Stuck marks a triaging ticket whose council failed and won't be run
	// again until the operator asks.
	Stuck bool `json:"stuck,omitempty"`
}

// Decide applies the project's routes to t. ready is the source's own answer
// to whether the ticket is unblocked and unassigned.
//
// An approval covers the flow the operator saw. If the ticket now goes to
// another one, because it was edited or judged again or because the routes
// changed, it is unapproved until the operator looks again.
func Decide(p *config.Project, t Ticket, ready bool) Decision {
	// Before any rule, so that a council never judges one either.
	if t.Type == TypeEpic {
		return Decision{State: Waiting, Why: "epic: the tickets in it run, it doesn't"}
	}
	d := Decision{State: Unrouted, Why: "no route matches"}
	if len(p.Routes) == 0 {
		d.Why = "no routes in mola.yaml"
	}
	for i, r := range p.Routes {
		miss := r.Match.Check(t.Type, t.Labels, t.Priority, t.Council.Fields)
		if miss == config.CouncilPending {
			// Later rules must not take a ticket this one may still claim.
			d = Decision{State: Triaging, Rule: i + 1, Why: fmt.Sprintf("rule %d is %s", i+1, config.CouncilPending)}
			if t.Council.Note != "" {
				d.Why += ": " + t.Council.Note
			}
			break
		}
		if miss == "" {
			d = Decision{State: Routed, Flow: r.Flow, Rule: i + 1, Why: fmt.Sprintf("rule %d: %s", i+1, r.Match)}
			break
		}
	}
	switch {
	case d.State == Unrouted:
	case t.Status != "" && t.Status != "open":
		d.State, d.Why = Waiting, "status is "+t.Status
	case d.State == Triaging:
		// The council judges open tickets, blocked and assigned ones too.
		d.Stuck = t.Council.Stuck
	case t.Assignee != "":
		d.State, d.Why = Waiting, "assigned to "+t.Assignee
	case !ready:
		d.State, d.Why = Waiting, "blocked or deferred"
	case !slices.Contains(t.Labels, p.Tickets.ApproveLabel):
		d.State, d.Why = Unapproved, "needs label "+p.Tickets.ApproveLabel
	case t.ApprovedFlow == "":
		d.State, d.Why = Unapproved, "the approval doesn't record a flow; approve it again to run "+d.Flow
	case t.ApprovedFlow != d.Flow:
		d.State, d.Why = Unapproved, fmt.Sprintf("approved to run %s, but now goes to %s; approve it again", t.ApprovedFlow, d.Flow)
	case t.withdrawn(p):
		d.State, d.Why = Unapproved, "your settings no longer approve it; approve it yourself to run "+d.Flow
	}
	return d
}

// withdrawn reports whether t has an approval that only the settings gave and
// no longer do.
func (t Ticket) withdrawn(p *config.Project) bool {
	return t.BySettings && !p.Approves(t.Type, t.Labels, t.Own)
}

// Approved reports whether t has an approval that counts for flow.
func (t Ticket) Approved(p *config.Project, flow string) bool {
	return slices.Contains(t.Labels, p.Tickets.ApproveLabel) && t.ApprovedFlow == flow && !t.withdrawn(p)
}

// NextStage says where t goes once the work of a run of flow is accepted, with
// the errors of config's. A ticket with no stage goes to the first one, unless
// the run already did that. Its flow tells, if the routes give it the first
// stage and no other. did is that stage then.
func NextStage(p *config.Project, t Ticket, flow string) (from, to, did string, err error) {
	from, to, err = p.Tickets.NextStage(t.Labels)
	if err != nil || from != "" || flow == "" {
		return from, to, "", err
	}
	at := t
	at.Council = Verdict{} // a rule that asks the council can't tell
	for i, stage := range p.Tickets.Stages {
		at.Labels = append(slices.Clone(t.Labels), config.StageLabel+stage)
		if (Decide(p, at, true).Flow == flow) != (i == 0) {
			return "", to, "", nil
		}
	}
	_, next, err := p.Tickets.NextStage([]string{config.StageLabel + to})
	return "", next, to, err
}

// ClaimPrefix marks a ticket assigned to a Mola run: "mola:<run-id>".
const ClaimPrefix = "mola:"

// The functions below change tickets. Only call them for an explicit operator
// decision; flows make their own changes.

// Approve labels t to run in the flow the operator saw, provided it still
// reads as they saw it. The event ID moves with every change, labels, type
// and priority included, so an unchanged ticket still has the route the
// operator saw, and the label is guarded by the revision read here.
//
// The council may have judged the same text again, so the route is decided
// again here too.
func Approve(ctx context.Context, src Source, p *config.Project, verdicts Verdicts, t Ticket, seen Decision) error {
	now, err := unchanged(ctx, src, t)
	if err != nil {
		return err
	}
	ts := []Ticket{now}
	if err := Judge(ctx, p, verdicts, ts); err != nil {
		return err
	}
	d := Decide(p, ts[0], true)
	switch {
	case d.Flow != seen.Flow && d.Flow != "":
		return fmt.Errorf("%s now goes to %s; check it again", t.ID, d.Flow)
	case d.Flow == "":
		return fmt.Errorf("%s has no flow to approve it for: %s", t.ID, d.Why)
	}
	return src.Approve(ctx, t.ID, d.Flow, Guard{Revision: now.Revision})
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
