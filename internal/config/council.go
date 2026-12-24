package config

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// TriggerCouncil marks the flow that judges tickets for routes. Mola runs it
// itself, once for each version of a ticket's text, so it is never polled.
const TriggerCouncil = "council"

// CouncilPending is what Match.Check reports when a rule's other conditions
// hold but the ticket has no council verdict yet.
const CouncilPending = "waiting for the council"

// MinCouncilRuns is the lowest max_objective_runs for a council. Runs that
// give no verdict count too, as do interrupted ones, and serve makes up to
// three of them in an outage before it leaves the ticket to the operator, who
// needs one that works.
const MinCouncilRuns = 4

// Council names the flow whose vote routes tickets. Its step must be a
// parallel vote over every field listed here. A field's verdict counts only
// when the step's quorum agreed on one of the listed values.
type Council struct {
	Flow   string                  `yaml:"flow"`
	Step   string                  `yaml:"step"`
	Fields map[string]List[string] `yaml:"fields"` // field -> allowed values
}

// written is the part of mola.yaml that defines a council, as the file has
// it, for CouncilHash.
type written struct {
	Agents    map[string]any `yaml:"agents"`
	Harnesses map[string]any `yaml:"harnesses"`
	Tickets   struct {
		Council any `yaml:"council"`
	} `yaml:"tickets"`
}

// CouncilHash names the council's definition: tickets.council, its flow file,
// the agents and custom harnesses the flow uses, and what its prompt files
// say now. A verdict holds only for the definition that gave it.
//
// The flow's limits and description are left out, because they don't change
// what the council is asked. Raising a limit must not discard every verdict.
//
// It hashes the YAML rather than the structs it decodes into, so a field
// added to them in a later Mola doesn't make every project pay to judge its
// tickets again. Comments and layout don't count.
func (p *Project) CouncilHash() (string, error) {
	fl := p.Flows[p.Tickets.Council.Flow]
	flow := maps.Clone(fl.written)
	delete(flow, "limits")
	delete(flow, "description")
	def := struct {
		Council any
		Flow    map[string]any
		// The first step in the file, which decoding to maps forgets.
		Start                      string
		Agents, Harnesses, Prompts map[string]any
	}{p.written.Tickets.Council, flow, fl.Start, map[string]any{}, map[string]any{}, map[string]any{}}
	agents, prompts := fl.uses()
	for len(agents) > 0 {
		name := agents[0]
		agents = agents[1:]
		if _, done := def.Agents[name]; done {
			continue
		}
		def.Agents[name] = p.written.Agents[name]
		a := p.Agents[name]
		agents = append(agents, a.Pool...)
		if h, ok := p.written.Harnesses[a.Harness]; ok {
			def.Harnesses[a.Harness] = h
		}
	}
	for _, f := range prompts {
		b, err := os.ReadFile(filepath.Join(p.Dir, f))
		if err != nil {
			return "", fmt.Errorf("tickets.council: flow %s: prompt_file: %w", fl.Name, err)
		}
		def.Prompts[f] = string(b)
	}
	b, err := yaml.Marshal(def)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(b)), nil
}

// uses lists the agents and prompt files named by the flow's steps.
func (f *Flow) uses() (agents, prompts []string) {
	add := func(agent, prompt string) {
		if agent != "" {
			agents = append(agents, agent)
		}
		if prompt != "" {
			prompts = append(prompts, prompt)
		}
	}
	for _, st := range f.Steps {
		add(st.Agent, st.PromptFile)
		if st.Parallel == nil {
			continue
		}
		add(st.Parallel.Judge, "")
		for _, b := range st.Parallel.Resolved() {
			add(b.Agent, b.PromptFile)
		}
	}
	return agents, prompts
}

// boundCouncil requires a limit on the council's runs for each ticket, since
// every edit to an open ticket is judged again before anyone approves it. The
// limit can't be on cost: a failed or interrupted call reports no price, and
// a cost limit refuses every run after one, so an outage would block the
// ticket for good.
func (f *Flow) boundCouncil() error {
	if err := f.boundPerTicket("council", "max_objective_runs"); err != nil {
		return err
	}
	if f.Limits.MaxObjectiveCost > 0 {
		return fmt.Errorf("flow %s: a council can't use max_objective_cost_usd, in its own limits or settings.limits, because one failed call would block its ticket for good; use max_objective_runs, and max_cost_usd to cap each run", f.Name)
	}
	if f.Limits.MaxObjectiveRuns < MinCouncilRuns {
		return fmt.Errorf("flow %s: a council needs max_objective_runs: %d or more, since runs that fail in an outage count", f.Name, MinCouncilRuns)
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
	if err := fl.boundCouncil(); err != nil {
		return err
	}
	st := fl.byID[c.Step]
	if st == nil || st.Parallel == nil || st.Parallel.SelectMode() != SelectVote {
		return fmt.Errorf("tickets.council: step %q of flow %s must be a parallel step with select: vote", c.Step, c.Flow)
	}
	// Two values can't both have a majority, so a tie never picks a route.
	if n := len(st.Parallel.Resolved()); 2*st.Parallel.Quorum <= n {
		return fmt.Errorf("tickets.council: step %s needs quorum: %d or more, a majority of its %d branches", c.Step, n/2+1, n)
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
