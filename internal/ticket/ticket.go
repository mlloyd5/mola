// Package ticket reads Beads tickets and decides which flow each one belongs
// to. It only reads: claiming and closing tickets stay in flow steps.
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
	"github.com/mlloyd5/mola/internal/proc"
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

// EventID is new for every edit to the ticket. It avoids the revision, which
// only bd show reports, at a cost of a fraction of a second per ticket. Beads
// does not count label changes as edits, so approval is rechecked before a run.
func (t Ticket) EventID() string {
	b, _ := json.Marshal([]any{t.UpdatedAt, t.Title, t.Description, t.Acceptance, t.Type, t.Priority})
	return fmt.Sprintf("%s@%x", t.ID, sha256.Sum256(b))[:len(t.ID)+17]
}

func (t Ticket) Event(d Decision) event.Event {
	labels := t.Labels
	if labels == nil {
		labels = []string{}
	}
	return event.Event{ID: t.EventID(), Data: map[string]any{
		"id": t.EventID(), config.TicketField: t.ID, "title": t.Title,
		"description": t.Description, "acceptance": t.Acceptance, "type": t.Type,
		"priority": t.Priority, "labels": labels, "route": d.Rule,
	}}
}

// States of a ticket with respect to routing.
const (
	Routed     = "routed"     // a flow will pick it up
	Unapproved = "unapproved" // needs the approval label
	Waiting    = "waiting"    // assigned, blocked or deferred in Beads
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

// Decide applies the project's routes to t. ready is Beads' own answer to
// whether the ticket is unblocked and unassigned.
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

// List returns tickets in any of the given Beads statuses.
func List(ctx context.Context, dir string, statuses ...string) ([]Ticket, error) {
	return bd(ctx, dir, "list", "--status", strings.Join(statuses, ","), "--limit", "0", "--json")
}

// Ready lists unassigned tickets with no open blockers.
func Ready(ctx context.Context, dir string) ([]Ticket, error) {
	return bd(ctx, dir, "ready", "--unassigned", "--limit", "0", "--json")
}

// Show returns one ticket with its revision.
func Show(ctx context.Context, dir, id string) (Ticket, error) {
	if !validID.MatchString(id) {
		return Ticket{}, fmt.Errorf("invalid ticket ID %q", id)
	}
	ts, err := bd(ctx, dir, "show", "--json", id)
	if err != nil {
		return Ticket{}, err
	}
	if len(ts) != 1 {
		return Ticket{}, fmt.Errorf("expected one ticket %s, got %d", id, len(ts))
	}
	if ts[0].Revision == "" {
		return Ticket{}, fmt.Errorf("bd show gave no revision for %s; Beads 1.4.0 or newer is required", id)
	}
	return ts[0], nil
}

// Two calls must fit inside an inbox claim (see trigger.Tickets.Current).
func run(ctx context.Context, dir string, args ...string) (string, error) {
	r, err := proc.Run(ctx, proc.Cmd{Name: "bd", Args: args, Dir: dir, Timeout: 20 * time.Second})
	if err != nil {
		return "", fmt.Errorf("bd %s: %w", args[0], err)
	}
	if r.ExitCode == 13 {
		return "", errors.New("the ticket changed in the meantime; nothing was written")
	}
	if r.ExitCode != 0 {
		msg, _, _ := strings.Cut(strings.TrimSpace(r.Stderr), "\n")
		return "", fmt.Errorf("bd %s: %s", args[0], msg)
	}
	return r.Stdout, nil
}

// ClaimPrefix marks a ticket assigned to a Mola run: "mola:<run-id>".
const ClaimPrefix = "mola:"

// The functions below change tickets. Only call them for an explicit operator
// decision; flows make their own changes.

// Approve labels t to run in the flow the operator saw, provided it still
// reads as they saw it. Labels can change the route without changing the
// text, so the route is decided again. Beads can't guard a label by revision,
// so an edit between this check and the write is still missed.
func Approve(ctx context.Context, p *config.Project, t Ticket, seen Decision) error {
	now, err := Show(ctx, p.Dir, t.ID)
	if err != nil {
		return err
	}
	if now.EventID() != t.EventID() || now.Status != t.Status || now.Assignee != t.Assignee {
		return fmt.Errorf("%s changed since you read it; check it again", t.ID)
	}
	if d := Decide(p, now, true); d.Flow != seen.Flow || d.Rule != seen.Rule {
		return fmt.Errorf("%s is now routed by %s; check it again", t.ID, d.Why)
	}
	_, err = run(ctx, p.Dir, "label", "add", t.ID, p.Tickets.ApproveLabel)
	return err
}

// Hold removes the approval label.
func Hold(ctx context.Context, dir, label, id string) error {
	_, err := run(ctx, dir, "label", "remove", id, label)
	return err
}

// Release returns a claimed ticket to the queue.
func Release(ctx context.Context, dir string, t Ticket) error {
	_, err := run(ctx, dir, "update", t.ID, "--if-assignee", t.Assignee, "--if-status", t.Status, "--status", "open", "--assignee", "")
	return err
}

// Complete closes a ticket after the operator accepted a run's work, provided
// its requirements are still the ones they judged the work against.
func Complete(ctx context.Context, dir string, t Ticket, runID string) error {
	now, err := Show(ctx, dir, t.ID)
	if err != nil {
		return err
	}
	if now.EventID() != t.EventID() || now.Status != t.Status || now.Assignee != t.Assignee {
		return fmt.Errorf("%s changed since you read it; check it again", t.ID)
	}
	_, err = run(ctx, dir, "update", t.ID, "--if-revision", now.Revision, "--if-assignee", t.Assignee, "--if-status", t.Status,
		"--status", "closed", "--append-notes", "Operator accepted Mola run "+runID)
	return err
}

// Close closes a ticket the operator decided not to do, provided it still
// reads as they saw it. note, already checked for secrets, goes in its notes.
func Close(ctx context.Context, dir string, t Ticket, note string) error {
	now, err := Show(ctx, dir, t.ID)
	if err != nil {
		return err
	}
	if now.EventID() != t.EventID() || now.Status != t.Status || now.Assignee != t.Assignee {
		return fmt.Errorf("%s changed since you read it; check it again", t.ID)
	}
	_, err = run(ctx, dir, "update", t.ID, "--if-revision", now.Revision, "--if-assignee", t.Assignee, "--if-status", t.Status,
		"--status", "closed", "--append-notes", note)
	return err
}

var validID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

func bd(ctx context.Context, dir string, args ...string) ([]Ticket, error) {
	out, err := run(ctx, dir, args...)
	if err != nil || strings.TrimSpace(out) == "" {
		return nil, err
	}
	var ts []Ticket
	if err := json.Unmarshal([]byte(out), &ts); err != nil {
		return nil, fmt.Errorf("bd %s: unexpected output: %w", args[0], err)
	}
	for _, t := range ts {
		if !validID.MatchString(t.ID) {
			return nil, fmt.Errorf("bd %s: unexpected ticket ID %q", args[0], t.ID)
		}
	}
	return ts, nil
}
