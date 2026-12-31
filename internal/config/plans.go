package config

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// TypeEpic is the ticket type that groups other tickets, such as the tasks of
// a plan. No route takes it.
const TypeEpic = "epic"

// StageLabel starts the label that holds a ticket's stage: "stage:build".
const StageLabel = "stage:"

// PlanWord is the form of the names that plans, their tasks and stages use in
// file names and labels.
var PlanWord = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,49}$`)

func (t *Tickets) validateStages() error {
	for i, s := range t.Stages {
		if !PlanWord.MatchString(s) {
			return fmt.Errorf("tickets.stages: %q must be up to 50 lowercase letters, digits and dashes", s)
		}
		if slices.Contains(t.Stages[:i], s) {
			return fmt.Errorf("tickets.stages: %s is listed twice", s)
		}
	}
	if len(t.Stages) > 0 && strings.HasPrefix(t.ApproveLabel, StageLabel) {
		return fmt.Errorf("tickets.approve_label can't start with %s, which mola advance changes", StageLabel)
	}
	return nil
}

// Why NextStage has no next stage for a ticket: its work is done, unlike with
// any other error.
var (
	ErrNoStages  = errors.New("mola.yaml has no stages to advance through; add tickets: {stages: [build, review]}, and routes that match labels: [stage:build] and so on")
	ErrLastStage = errors.New("the last stage; accept the work with mola ticket close")
)

// NextStage reads the stage from a ticket's labels, and says which comes
// next. For a ticket with no stage that is the first one.
func (t *Tickets) NextStage(labels []string) (from, to string, err error) {
	if len(t.Stages) == 0 {
		return "", "", ErrNoStages
	}
	var on []string
	for _, l := range labels {
		if s, ok := strings.CutPrefix(l, StageLabel); ok {
			on = append(on, s)
		}
	}
	switch len(on) {
	case 0:
		return "", t.Stages[0], nil
	case 1:
		from = on[0]
	default:
		return "", "", fmt.Errorf("it has more than one stage label (%s%s); remove all but one with mola ticket label <id> <label> -remove", StageLabel, strings.Join(on, ", "+StageLabel))
	}
	switch i := slices.Index(t.Stages, from); i {
	case -1:
		return "", "", fmt.Errorf("its stage %q isn't in tickets.stages (%s); change its stage label with mola ticket label", from, strings.Join(t.Stages, ", "))
	case len(t.Stages) - 1:
		return "", "", fmt.Errorf("%s is %w", from, ErrLastStage)
	default:
		return from, t.Stages[i+1], nil
	}
}

// ReadsCheck reports whether something in the flow could run the named check,
// or passes on the one a ticket asks for.
func (p *Project) ReadsCheck(fl *Flow, name string) bool {
	for _, plan := range p.HookPlans(fl) {
		if slices.ContainsFunc(plan.Hooks, func(h HookUse) bool { return h.Check == name || strings.Contains(h.Check, "{{") }) {
			return true
		}
	}
	return slices.ContainsFunc(fl.Steps, func(st *Step) bool {
		return st.Kind == KindAccept || strings.Contains(st.Shell+st.Gate+st.Prompt, ".check")
	})
}
