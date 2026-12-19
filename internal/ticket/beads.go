package ticket

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/proc"
)

// Beads reads and writes tickets in the Beads project at Dir by running bd.
type Beads struct {
	Dir string
}

func (b Beads) List(ctx context.Context, statuses ...string) ([]Ticket, error) {
	return b.tickets(ctx, "list", "--status", strings.Join(statuses, ","), "--limit", "0", "--json")
}

func (b Beads) Ready(ctx context.Context) ([]Ticket, error) {
	return b.tickets(ctx, "ready", "--unassigned", "--limit", "0", "--json")
}

func (b Beads) Show(ctx context.Context, id string) (Ticket, error) {
	if !validID.MatchString(id) {
		return Ticket{}, fmt.Errorf("invalid ticket ID %q", id)
	}
	ts, err := b.tickets(ctx, "show", "--json", id)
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

func (b Beads) AddLabel(ctx context.Context, id, label string, g Guard) error {
	return b.label(ctx, "add", id, label, g)
}

func (b Beads) RemoveLabel(ctx context.Context, id, label string, g Guard) error {
	return b.label(ctx, "remove", id, label, g)
}

func (b Beads) label(ctx context.Context, op, id, label string, g Guard) error {
	if !g.empty() {
		return errors.New("Beads can't guard a label change")
	}
	_, err := b.run(ctx, "label", op, id, label)
	return err
}

// Update writes its flags in one fixed order.
func (b Beads) Update(ctx context.Context, id string, g Guard, c Change) error {
	args := []string{"update", id}
	if g.Revision != "" {
		args = append(args, "--if-revision", g.Revision)
	}
	if g.Assignee != nil {
		args = append(args, "--if-assignee", *g.Assignee)
	}
	if g.Status != nil {
		args = append(args, "--if-status", *g.Status)
	}
	if c.Status != nil {
		args = append(args, "--status", *c.Status)
	}
	if c.Assignee != nil {
		args = append(args, "--assignee", *c.Assignee)
	}
	if c.Note != "" {
		args = append(args, "--append-notes", c.Note)
	}
	_, err := b.run(ctx, args...)
	return err
}

// EventID is new for every edit to the ticket's text. It avoids the revision,
// which only bd show reports, at a cost of a fraction of a second per ticket.
// Beads does not count label changes as edits, so approval is rechecked
// before a run.
func (Beads) EventID(t Ticket) string {
	b, _ := json.Marshal([]any{t.UpdatedAt, t.Title, t.Description, t.Acceptance, t.Type, t.Priority})
	return fmt.Sprintf("%s@%x", t.ID, sha256.Sum256(b))[:len(t.ID)+17]
}

func (Beads) GuardsLabels() bool { return false }

func (Beads) Close() error { return nil }

// Export returns bd export's output: one JSON object per ticket, with its
// labels, dependencies and comments. It only reads Beads.
func (b Beads) Export(ctx context.Context) (string, error) {
	return b.runFor(ctx, 2*time.Minute, "export")
}

// Two calls must fit inside an inbox claim (see trigger.Tickets.Current).
func (b Beads) run(ctx context.Context, args ...string) (string, error) {
	return b.runFor(ctx, 20*time.Second, args...)
}

func (b Beads) runFor(ctx context.Context, timeout time.Duration, args ...string) (string, error) {
	r, err := proc.Run(ctx, proc.Cmd{Name: "bd", Args: args, Dir: b.Dir, Timeout: timeout})
	if err != nil {
		return "", fmt.Errorf("bd %s: %w", args[0], err)
	}
	if r.ExitCode == 13 {
		return "", ErrChanged
	}
	if r.ExitCode != 0 {
		msg, _, _ := strings.Cut(strings.TrimSpace(r.Stderr), "\n")
		return "", fmt.Errorf("bd %s: %s", args[0], msg)
	}
	return r.Stdout, nil
}

func (b Beads) tickets(ctx context.Context, args ...string) ([]Ticket, error) {
	out, err := b.run(ctx, args...)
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
