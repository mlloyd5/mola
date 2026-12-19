package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// TriggerTicket marks a flow that receives tickets from the project's routes.
const TriggerTicket = "ticket"

// TicketField is the event field that identifies a ticket across its runs.
const TicketField = "issue"

// Tickets configures the project's tickets and how they become eligible.
type Tickets struct {
	// Source is where tickets live: native (tickets.db, mola ticket) or
	// beads (bd). Required with routes; otherwise native.
	Source string `yaml:"source"`
	// ApproveLabel must be on a ticket before any flow may run it.
	ApproveLabel string `yaml:"approve_label"` // default "approved"
	// Prefix starts the IDs of tickets created by mola ticket.
	Prefix string `yaml:"prefix"` // default "t"
}

// Ticket sources. A project has one at a time; nothing syncs between them.
const (
	SourceNative = "native"
	SourceBeads  = "beads"
)

// checkSource refuses a missing source wherever guessing could switch a
// project's tickets: routing reads them, or Beads is already in use. The
// .beads/ check needs a mola.yaml, since a repository that uses Beads
// without Mola has no setting to fix.
func (t *Tickets) checkSource(dir string, routed, hasFile bool) error {
	switch t.Source {
	case SourceNative, SourceBeads:
		return nil
	case "":
	default:
		return fmt.Errorf("unknown tickets.source %q (want native or beads)", t.Source)
	}
	if routed {
		// Before tickets.source, routes always read Beads, so an upgraded
		// project needs to hear what keeps that.
		return errors.New("mola.yaml: tickets.source is required with routes. Routes read Beads (bd) until now: set tickets: {source: beads} to keep that, or {source: native} to use mola ticket")
	}
	if fi, err := os.Stat(filepath.Join(dir, ".beads")); hasFile && err == nil && fi.IsDir() {
		return errors.New("mola.yaml: this project has .beads/ but no tickets.source; set tickets: {source: beads} to keep using bd, or {source: native} for mola ticket")
	}
	t.Source = SourceNative
	return nil
}

// validPrefix is ticketdb's rule, repeated because ticketdb imports config
// through ticket.
var validPrefix = regexp.MustCompile(`^[a-z][a-z0-9]*$`)

// Route sends matching tickets to a flow. Routes are tried in file order and
// the first match wins, so each ticket has at most one destination.
type Route struct {
	Match *Match `yaml:"match"`
	Flow  string `yaml:"flow"`
}

// Match lists conditions that must all hold. An empty Match accepts anything.
type Match struct {
	Type     List[string] `yaml:"type"`     // any of these types
	Labels   List[string] `yaml:"labels"`   // all of these labels
	Priority List[int]    `yaml:"priority"` // any of these priorities
}

// List accepts a single YAML value or a sequence.
type List[T any] []T

func (l *List[T]) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.SequenceNode {
		v := []T{}
		if err := n.Decode(&v); err != nil {
			return err
		}
		*l = v
		return nil
	}
	var v T
	if err := n.Decode(&v); err != nil {
		return err
	}
	*l = List[T]{v}
	return nil
}

// Check returns "" when the ticket's fields match, or the first reason they don't.
func (m Match) Check(typ string, labels []string, priority int) string {
	if len(m.Type) > 0 && !slices.Contains(m.Type, typ) {
		return fmt.Sprintf("type is %s, not %s", typ, strings.Join(m.Type, " or "))
	}
	for _, l := range m.Labels {
		if !slices.Contains(labels, l) {
			return fmt.Sprintf("no label %s", l)
		}
	}
	if len(m.Priority) > 0 && !slices.Contains(m.Priority, priority) {
		return fmt.Sprintf("priority is %d, not %s", priority, joinInts(m.Priority))
	}
	return ""
}

func (m Match) empty() bool { return len(m.Type)+len(m.Labels)+len(m.Priority) == 0 }

func (m Match) String() string {
	var parts []string
	if len(m.Type) > 0 {
		parts = append(parts, "type "+strings.Join(m.Type, " or "))
	}
	if len(m.Labels) > 0 {
		parts = append(parts, "label "+strings.Join(m.Labels, " + "))
	}
	if len(m.Priority) > 0 {
		parts = append(parts, "priority "+joinInts(m.Priority))
	}
	if len(parts) == 0 {
		return "any ticket"
	}
	return strings.Join(parts, ", ")
}

func joinInts(v []int) string {
	s := make([]string, len(v))
	for i, n := range v {
		s[i] = fmt.Sprint(n)
	}
	return strings.Join(s, " or ")
}

func (p *Project) validateRoutes() error {
	used := map[string]bool{}
	for i, r := range p.Routes {
		if r.Match == nil {
			return fmt.Errorf("route %d: match is required; use match: {} to accept any ticket", i+1)
		}
		for name, empty := range map[string]bool{
			"type":     r.Match.Type != nil && len(r.Match.Type) == 0 || slices.Contains(r.Match.Type, ""),
			"labels":   r.Match.Labels != nil && len(r.Match.Labels) == 0 || slices.Contains(r.Match.Labels, ""),
			"priority": r.Match.Priority != nil && len(r.Match.Priority) == 0,
		} {
			if empty {
				return fmt.Errorf("route %d: %s must not be empty", i+1, name)
			}
		}
		// Approving or holding a ticket changes this label; if a route read it,
		// the operator's decision would move the ticket to a flow they never saw.
		if slices.Contains(r.Match.Labels, p.Tickets.ApproveLabel) {
			return fmt.Errorf("route %d: labels must not include the approval label %s; approval gates a route, it can't choose one", i+1, p.Tickets.ApproveLabel)
		}
		if r.Match.empty() && i != len(p.Routes)-1 {
			return fmt.Errorf("route %d accepts any ticket, so the routes after it can never match", i+1)
		}
		fl := p.Flows[r.Flow]
		if fl == nil {
			return fmt.Errorf("route %d: unknown flow %q", i+1, r.Flow)
		}
		if fl.Trigger.Type != TriggerTicket {
			return fmt.Errorf("route %d: flow %s needs trigger type ticket", i+1, r.Flow)
		}
		used[r.Flow] = true
	}
	for name, fl := range p.Flows {
		if fl.Trigger.Type != TriggerTicket {
			continue
		}
		if !used[name] {
			return fmt.Errorf("flow %s has a ticket trigger but no route sends it tickets", name)
		}
		// Every edit to a ticket is a new event. Without a bound, a flow that
		// edits its own ticket without claiming it would run forever.
		if f := fl.Limits.ObjectiveFields; len(f) != 1 || f[0] != TicketField {
			return fmt.Errorf("flow %s: ticket flows need limits.objective_fields: [%s] with max_objective_runs or max_objective_cost_usd", name, TicketField)
		}
	}
	return nil
}
