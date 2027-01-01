package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	approveKey = "autonomy.approve"
	closeKey   = "autonomy.close"

	// Never allows nothing, wherever a setting can allow something.
	Never = "never"
	// CloseAccepted lets Mola close or advance the ticket of accepted work.
	CloseAccepted = "accepted"
)

// Approve says which tickets Mola approves in the owner's place: those of any
// of the types with all of the labels. The zero value is `never`. The lists are
// sorted, so that equal rules compare as equal.
type Approve struct {
	Types       []string
	Labels      []string
	FiledByRuns bool // also those that a run filed
}

// Any reports whether the rule can approve anything.
func (a *Approve) Any() bool { return a != nil && len(a.Types)+len(a.Labels) > 0 }

// Match reports whether the rule covers a ticket with this type and these
// labels. Who filed it is up to the caller.
func (a *Approve) Match(typ string, labels []string) bool {
	return a.Any() && (len(a.Types) == 0 || slices.Contains(a.Types, typ)) &&
		!slices.ContainsFunc(a.Labels, func(l string) bool { return !slices.Contains(labels, l) })
}

func (a *Approve) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode && n.Value == Never {
		*a = Approve{}
		return nil
	}
	var v struct {
		Type        List[string] `yaml:"type"`
		Labels      List[string] `yaml:"labels"`
		FiledByRuns bool         `yaml:"filed_by_runs"`
	}
	if err := decodeStrict(n, &v); err != nil {
		return err
	}
	if len(v.Type)+len(v.Labels) == 0 || slices.Contains(v.Type, "") || slices.Contains(v.Labels, "") {
		return errors.New("type or labels is needed")
	}
	*a = Approve{Types: sorted(v.Type), Labels: sorted(v.Labels), FiledByRuns: v.FiledByRuns}
	return nil
}

func (a Approve) MarshalJSON() ([]byte, error) {
	if !a.Any() {
		return json.Marshal(Never)
	}
	return json.Marshal(struct {
		Type        []string `json:"type,omitempty"`
		Labels      []string `json:"labels,omitempty"`
		FiledByRuns bool     `json:"filed_by_runs"`
	}{a.Types, a.Labels, a.FiledByRuns})
}

func (a *Approve) String() string {
	if !a.Any() {
		return Never
	}
	var parts []string
	if len(a.Types) > 0 {
		parts = append(parts, "type "+strings.Join(a.Types, " or "))
	}
	if len(a.Labels) > 0 {
		parts = append(parts, "label "+strings.Join(a.Labels, " + "))
	}
	if a.FiledByRuns {
		parts = append(parts, "also filed by runs")
	}
	return strings.Join(parts, ", ")
}

// sorted is a sorted copy without duplicates, nil if there is nothing.
func sorted(list []string) []string {
	if len(list) == 0 {
		return nil
	}
	return slices.Compact(slices.Sorted(slices.Values(list)))
}

// both approves what a and b approve.
func both(a, b Approve) Approve {
	out := Approve{Types: a.Types, Labels: sorted(slices.Concat(a.Labels, b.Labels)), FiledByRuns: a.FiledByRuns && b.FiledByRuns}
	switch {
	case !a.Any() || !b.Any():
		return Approve{}
	case len(a.Types) == 0:
		out.Types = b.Types
	case len(b.Types) > 0:
		out.Types = sorted(slices.DeleteFunc(slices.Clone(a.Types), func(t string) bool { return !slices.Contains(b.Types, t) }))
		if out.Types == nil { // no type at all, which isn't the same as any type
			return Approve{}
		}
	}
	return out
}

// needsCap refuses to approve tickets without a daily cap: nobody would look
// at what they cost before it is spent.
func (s OwnerSettings) needsCap() error {
	if s.Autonomy.Approve.Any() && s.USDPerDay == nil {
		return fmt.Errorf("%s needs a daily cap: set %s as well, or write %[1]s: never", approveKey, capKey)
	}
	return nil
}

// Approves reports whether the owner's settings approve a ticket with this type
// and these labels at this moment. own says that the operator filed it.
func (p *Project) Approves(typ string, labels []string, own bool) bool {
	s, _ := p.SettingsNow()
	rule := s.Autonomy.Approve
	return rule.Match(typ, labels) && (own || rule.FiledByRuns)
}

// approveWarnings names what keeps an approve rule from doing anything.
func (p *Project) approveWarnings(a *Approve) (out []string) {
	if !a.Any() {
		return nil
	}
	if slices.Contains(a.Labels, p.Tickets.ApproveLabel) {
		out = append(out, fmt.Sprintf("%s: a ticket with the label %s is approved already, so this rule approves none; use a label of its own", approveKey, p.Tickets.ApproveLabel))
	}
	if slices.Contains(a.Types, TypeEpic) {
		out = append(out, approveKey+": an epic never runs, so type epic has no effect")
	}
	var unbounded []string
	for _, r := range p.Routes {
		if p.Flows[r.Flow].Limits.MaxObjectiveRuns == 0 && !slices.Contains(unbounded, r.Flow) {
			unbounded = append(unbounded, r.Flow)
		}
	}
	if len(unbounded) > 0 {
		out = append(out, fmt.Sprintf("%s approves no ticket for a flow without limits.max_objective_runs: %s", approveKey, strings.Join(unbounded, ", ")))
	}
	return out
}
