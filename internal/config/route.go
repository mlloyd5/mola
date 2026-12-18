package config

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// TriggerTicket marks a flow that receives tickets from the project's routes.
const TriggerTicket = "ticket"

// TicketField is the event field that identifies a ticket across its runs.
const TicketField = "issue"

// TriggerCouncil marks the flow that judges tickets for routes. Mola runs it
// itself, once per ticket revision, so it is never polled.
const TriggerCouncil = "council"

// CouncilPending is what Match.Check reports when a rule's other conditions
// hold but the ticket has no council verdict yet.
const CouncilPending = "waiting for the council"

// Tickets configures the project's tickets and how they become eligible.
type Tickets struct {
	// Source is where tickets live. Mola keeps them itself, so the only
	// value is native, which is also what an empty one means. Setting it
	// says the project chose the native store, which quiets the check for
	// tickets left in Beads (ticketdb.CheckMoved).
	Source string `yaml:"source"`
	// ApproveLabel must be on a ticket before any flow may run it.
	ApproveLabel string `yaml:"approve_label"` // default "approved"
	// Prefix starts the IDs of tickets created by mola ticket.
	Prefix  string   `yaml:"prefix"` // default "t"
	Council *Council `yaml:"council"`
}

// Council names the flow whose vote routes tickets. Its step must be a
// parallel vote over every field listed here. A field's verdict counts only
// when the step's quorum agreed on one of the listed values.
type Council struct {
	Flow   string                  `yaml:"flow"`
	Step   string                  `yaml:"step"`
	Fields map[string]List[string] `yaml:"fields"` // field -> allowed values
}

// SourceNative is the one ticket source: tickets.db, read and written by
// mola ticket.
const SourceNative = "native"

// checkSource refuses a source other than native. Beads was the other one
// until Mola dropped its adapter; a project still set to it is told how to
// move rather than started with an empty board.
func (t *Tickets) checkSource() error {
	switch t.Source {
	case "", SourceNative:
		return nil
	case "beads":
		return errors.New("mola.yaml: tickets.source: beads is no longer supported; Mola keeps tickets itself in .mola/tickets.db. " +
			"To move this project's tickets, remove tickets.source from mola.yaml, then run mola ticket import -from-beads " +
			"(it runs bd export, or reads a bd export file you name). If they are already in tickets.db, just remove the line")
	}
	return fmt.Errorf("mola.yaml: unknown tickets.source %q (the only source is native, which is also the default)", t.Source)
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
	// Council lists fields of the council's verdict; each must be one of
	// its values. A field the council split on matches nothing.
	Council map[string]List[string] `yaml:"council"`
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

// Check returns "" when the ticket's fields match, or the first reason they
// don't. council is the ticket's verdict, nil if the council hasn't judged
// it; then a rule whose other conditions hold returns CouncilPending.
func (m Match) Check(typ string, labels []string, priority int, council map[string]string) string {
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
	if len(m.Council) > 0 && council == nil {
		return CouncilPending
	}
	for _, f := range slices.Sorted(maps.Keys(m.Council)) {
		v, ok := council[f]
		if !ok {
			return fmt.Sprintf("the council split on %s", f)
		}
		if !slices.Contains(m.Council[f], v) {
			return fmt.Sprintf("the council says %s is %s, not %s", f, v, strings.Join(m.Council[f], " or "))
		}
	}
	return ""
}

func (m Match) empty() bool { return len(m.Type)+len(m.Labels)+len(m.Priority)+len(m.Council) == 0 }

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
	for _, f := range slices.Sorted(maps.Keys(m.Council)) {
		parts = append(parts, "council "+f+" "+strings.Join(m.Council[f], " or "))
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
	if err := p.validateCouncil(); err != nil {
		return err
	}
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
		for f, values := range r.Match.Council {
			c := p.Tickets.Council
			if c == nil {
				return fmt.Errorf("route %d: council needs tickets.council in mola.yaml", i+1)
			}
			allowed, ok := c.Fields[f]
			if !ok {
				return fmt.Errorf("route %d: council field %s is not in tickets.council.fields", i+1, f)
			}
			if len(values) == 0 {
				return fmt.Errorf("route %d: council %s must not be empty", i+1, f)
			}
			for _, v := range values {
				if !slices.Contains(allowed, v) {
					return fmt.Errorf("route %d: council %s can't be %q; tickets.council.fields allows %s", i+1, f, v, strings.Join(allowed, ", "))
				}
			}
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

func (p *Project) validateCouncil() error {
	c := p.Tickets.Council
	for name, fl := range p.Flows {
		if fl.Trigger.Type == TriggerCouncil && (c == nil || c.Flow != name) {
			return fmt.Errorf("flow %s has a council trigger but tickets.council doesn't name it", name)
		}
	}
	if c == nil {
		return nil
	}
	fl := p.Flows[c.Flow]
	if fl == nil {
		return fmt.Errorf("tickets.council: unknown flow %q", c.Flow)
	}
	if fl.Trigger.Type != TriggerCouncil {
		return fmt.Errorf("tickets.council: flow %s needs trigger type council", c.Flow)
	}
	st := fl.byID[c.Step]
	if st == nil || st.Parallel == nil || st.Parallel.SelectMode() != SelectVote {
		return fmt.Errorf("tickets.council: step %q of flow %s must be a parallel step with select: vote", c.Step, c.Flow)
	}
	if len(c.Fields) == 0 {
		return fmt.Errorf("tickets.council: fields must list the verdict's fields and their values")
	}
	for f, values := range c.Fields {
		if !slices.Contains(st.Parallel.VoteFields, f) {
			return fmt.Errorf("tickets.council: step %s must list %s in vote_fields", c.Step, f)
		}
		if len(values) == 0 {
			return fmt.Errorf("tickets.council: field %s needs at least one value", f)
		}
		for _, v := range values {
			// Votes compare trimmed, lower-case strings, so values must too.
			if v == "" || v != strings.ToLower(strings.TrimSpace(v)) {
				return fmt.Errorf("tickets.council: value %q of %s must be lower case without surrounding spaces", v, f)
			}
		}
	}
	return nil
}
