// Package config loads a mola project: mola.yaml (settings, agents, custom
// harnesses) plus every flow under flows/.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/mlloyd5/mola/internal/harness"
	"github.com/mlloyd5/mola/internal/workspace"
)

// Edge targets with special meaning.
const (
	Done = "done"
	Fail = "fail"
)

// Project is a fully loaded and validated mola project.
type Project struct {
	Dir       string
	Settings  Settings
	Agents    map[string]Agent
	Harnesses map[string]HarnessDef
	Flows     map[string]*Flow
}

// Settings are project-wide knobs from mola.yaml.
type Settings struct {
	Workspace struct {
		Backend string `yaml:"backend"`
	} `yaml:"workspace"`
	StateDir     string   `yaml:"state_dir"`     // default .mola
	PollInterval Duration `yaml:"poll_interval"` // default poll cadence for triggers without `every`
	Limits       Limits   `yaml:"limits"`        // defaults applied to every flow
}

// Agent binds a harness, a model and harness flags under one name. An agent
// with Pool set is instead a bandit over concrete agents (see pool.go).
type Agent struct {
	Harness string            `yaml:"harness"`
	Model   string            `yaml:"model"`
	Args    []string          `yaml:"args"`
	Workdir string            `yaml:"workdir"` // template, relative to project dir
	Env     map[string]string `yaml:"env"`
	Timeout Duration          `yaml:"timeout"`

	// pool
	Pool       []string `yaml:"pool"`        // concrete agent names
	Strategy   string   `yaml:"strategy"`    // thompson (default) | ucb | epsilon | round_robin
	Epsilon    float64  `yaml:"epsilon"`     // epsilon-greedy exploration rate
	Sticky     *bool    `yaml:"sticky"`      // default true: one arm per run
	Reward     string   `yaml:"reward"`      // run (default) | score
	CostWeight float64  `yaml:"cost_weight"` // reward -= cost_weight * arm cost (USD)
	MinPulls   int      `yaml:"min_pulls"`   // default 1
}

// HarnessDef declares a custom command harness. The prompt is sent on stdin;
// each command element is a template that can use {{.Model}}.
type HarnessDef struct {
	Command []string `yaml:"command"`
}

// Limits bound a single run of a flow. Zero means unlimited.
type Limits struct {
	MaxSteps    int      `yaml:"max_steps"`
	MaxCostUSD  float64  `yaml:"max_cost_usd"`
	MaxDuration Duration `yaml:"max_duration"`
}

func (l Limits) merge(def Limits) Limits {
	if l.MaxSteps == 0 {
		l.MaxSteps = def.MaxSteps
	}
	if l.MaxCostUSD == 0 {
		l.MaxCostUSD = def.MaxCostUSD
	}
	if l.MaxDuration == 0 {
		l.MaxDuration = def.MaxDuration
	}
	return l
}

// Trigger describes how events for a flow are produced.
type Trigger struct {
	Type     string   `yaml:"type"`     // manual | cron | script | github_pr
	Schedule string   `yaml:"schedule"` // cron expression (cron)
	Every    Duration `yaml:"every"`    // poll interval (script, github_pr)
	Command  string   `yaml:"command"`  // script trigger command, run via sh -c
	Repos    []string `yaml:"repos"`    // github_pr
	State    string   `yaml:"state"`    // github_pr: open | closed | merged | all (default open)
	Backfill bool     `yaml:"backfill"` // fire for existing items on first poll
}

// Flow is a graph of steps started by a trigger. Cycles are allowed; Limits
// and per-step MaxVisits keep loops bounded.
type Flow struct {
	Name        string         `yaml:"-"`
	Path        string         `yaml:"-"`
	Description string         `yaml:"description"`
	Trigger     Trigger        `yaml:"trigger"`
	Vars        map[string]any `yaml:"vars"`
	Start       string         `yaml:"start"`
	Limits      Limits         `yaml:"limits"`
	Steps       []*Step        `yaml:"-"`
	byID        map[string]*Step
}

// Step returns the step with the given id, or nil.
func (f *Flow) Step(id string) *Step { return f.byID[id] }

// Step kinds.
const (
	KindPrompt = "prompt"
	KindShell  = "shell"
	KindGate   = "gate"
	KindScore  = "score"
)

// Step is one node of a flow. Exactly one of agent (+prompt), shell, gate or
// score selects its kind.
type Step struct {
	ID   string `yaml:"-"`
	Kind string `yaml:"-"`

	// prompt
	Agent      string `yaml:"agent"`
	Prompt     string `yaml:"prompt"`      // inline template
	PromptFile string `yaml:"prompt_file"` // template file, relative to project dir
	Workdir    string `yaml:"workdir"`     // template; overrides the agent's workdir

	// shell / gate / score: a command template run via sh -c in the project dir
	Shell string `yaml:"shell"`
	Gate  string `yaml:"gate"`
	Score string `yaml:"score"`

	// parallel: fan a prompt out to several branches (see parallel.go)
	Parallel *Parallel `yaml:"parallel"`

	// score
	Goal     string `yaml:"goal"`     // e.g. ">= 0.9"; met → then
	Minimize bool   `yaml:"minimize"` // lower scores are better
	Patience int    `yaml:"patience"` // consecutive non-improving scores before plateau

	// edges
	Next    string `yaml:"next"`    // prompt, shell
	Then    string `yaml:"then"`    // gate pass / score goal met
	Else    string `yaml:"else"`    // gate fail / score goal not met
	Regress string `yaml:"regress"` // score got worse than best (optional, defaults to else)
	Plateau string `yaml:"plateau"` // patience exhausted (optional, run ends as plateau)

	Output    string   `yaml:"output"` // text (default) | json
	Timeout   Duration `yaml:"timeout"`
	MaxVisits int      `yaml:"max_visits"`
}

// Duration is a time.Duration that unmarshals from strings like "30m".
type Duration time.Duration

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("line %d: %w", n.Line, err)
	}
	*d = Duration(v)
	return nil
}

// D returns the value as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

type projectFile struct {
	Settings  Settings              `yaml:"settings"`
	Agents    map[string]Agent      `yaml:"agents"`
	Harnesses map[string]HarnessDef `yaml:"harnesses"`
}

// flowFile mirrors Flow but keeps steps as a node so their order survives.
type flowFile struct {
	Flow  `yaml:",inline"`
	Steps yaml.Node `yaml:"steps"`
}

// Load reads and validates the project rooted at dir.
func Load(dir string) (*Project, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	p := &Project{Dir: abs, Agents: map[string]Agent{}, Harnesses: map[string]HarnessDef{}, Flows: map[string]*Flow{}}

	var pf projectFile
	if b, err := os.ReadFile(filepath.Join(abs, "mola.yaml")); err == nil {
		if err := strictUnmarshal(b, &pf); err != nil {
			return nil, fmt.Errorf("mola.yaml: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	p.Settings = pf.Settings
	switch p.Settings.Workspace.Backend {
	case "":
		p.Settings.Workspace.Backend = workspace.Git
	case workspace.Git, workspace.Worktrunk:
	default:
		return nil, fmt.Errorf("unknown workspace backend %q (want git or worktrunk)", p.Settings.Workspace.Backend)
	}
	if p.Settings.StateDir == "" {
		p.Settings.StateDir = ".mola"
	}
	if !filepath.IsAbs(p.Settings.StateDir) {
		p.Settings.StateDir = filepath.Join(abs, p.Settings.StateDir)
	}
	if p.Settings.PollInterval == 0 {
		p.Settings.PollInterval = Duration(time.Minute)
	}
	if p.Settings.Limits.MaxSteps == 0 {
		p.Settings.Limits.MaxSteps = 50
	}
	for k, v := range pf.Agents {
		p.Agents[k] = v
	}
	for k, v := range pf.Harnesses {
		p.Harnesses[k] = v
	}

	files, _ := filepath.Glob(filepath.Join(abs, "flows", "*.yaml"))
	more, _ := filepath.Glob(filepath.Join(abs, "flows", "*.yml"))
	files = append(files, more...)
	sort.Strings(files)
	for _, f := range files {
		fl, err := loadFlow(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rel(abs, f), err)
		}
		if _, dup := p.Flows[fl.Name]; dup {
			return nil, fmt.Errorf("%s: duplicate flow name %q", rel(abs, f), fl.Name)
		}
		fl.Limits = fl.Limits.merge(p.Settings.Limits)
		p.Flows[fl.Name] = fl
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	return p, nil
}

func loadFlow(path string) (*Flow, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ff flowFile
	if err := strictUnmarshal(b, &ff); err != nil {
		return nil, err
	}
	fl := ff.Flow
	fl.Path = path
	fl.Name = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	fl.byID = map[string]*Step{}
	if ff.Steps.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("steps: must be a mapping of step id to step")
	}
	for i := 0; i+1 < len(ff.Steps.Content); i += 2 {
		id := ff.Steps.Content[i].Value
		var st Step
		dec := ff.Steps.Content[i+1]
		if err := decodeStrict(dec, &st); err != nil {
			return nil, fmt.Errorf("step %s: %w", id, err)
		}
		st.ID = id
		if id == Done || id == Fail {
			return nil, fmt.Errorf("step id %q is reserved", id)
		}
		if _, dup := fl.byID[id]; dup {
			return nil, fmt.Errorf("duplicate step %q", id)
		}
		fl.Steps = append(fl.Steps, &st)
		fl.byID[id] = &st
	}
	if len(fl.Steps) == 0 {
		return nil, fmt.Errorf("flow has no steps")
	}
	if fl.Start == "" {
		fl.Start = fl.Steps[0].ID
	}
	if fl.Trigger.Type == "" {
		fl.Trigger.Type = "manual"
	}
	return &fl, nil
}

func (p *Project) validate() error {
	for name, a := range p.Agents {
		if a.IsPool() {
			if err := p.validatePool(name, a); err != nil {
				return err
			}
			continue
		}
		if err := a.checkNotPool(name); err != nil {
			return err
		}
		if a.Harness == "" {
			return fmt.Errorf("agent %s: harness is required", name)
		}
		if _, ok := p.Harnesses[a.Harness]; !ok && !harness.IsBuiltin(a.Harness) {
			return fmt.Errorf("agent %s: unknown harness %q", name, a.Harness)
		}
	}
	for name, h := range p.Harnesses {
		if len(h.Command) == 0 {
			return fmt.Errorf("harness %s: command is required", name)
		}
	}
	for _, fl := range p.Flows {
		if err := p.validateFlow(fl); err != nil {
			return fmt.Errorf("flow %s: %w", fl.Name, err)
		}
	}
	return nil
}

func (p *Project) validateFlow(fl *Flow) error {
	switch fl.Trigger.Type {
	case "manual":
	case "cron":
		if fl.Trigger.Schedule == "" {
			return fmt.Errorf("trigger: cron needs schedule")
		}
	case "script":
		if fl.Trigger.Command == "" {
			return fmt.Errorf("trigger: script needs command")
		}
	case "github_pr":
		if len(fl.Trigger.Repos) == 0 {
			return fmt.Errorf("trigger: github_pr needs repos")
		}
	default:
		return fmt.Errorf("trigger: unknown type %q", fl.Trigger.Type)
	}
	if fl.byID[fl.Start] == nil {
		return fmt.Errorf("start step %q not found", fl.Start)
	}
	edge := func(st *Step, field, target string, required bool) error {
		if target == "" {
			if required {
				return fmt.Errorf("step %s: %s is required", st.ID, field)
			}
			return nil
		}
		if target == Done || target == Fail || fl.byID[target] != nil {
			return nil
		}
		return fmt.Errorf("step %s: %s points to unknown step %q", st.ID, field, target)
	}
	for _, st := range fl.Steps {
		kinds := 0
		if st.Agent != "" || st.Prompt != "" || st.PromptFile != "" {
			kinds++
			st.Kind = KindPrompt
		}
		if st.Shell != "" {
			kinds++
			st.Kind = KindShell
		}
		if st.Gate != "" {
			kinds++
			st.Kind = KindGate
		}
		if st.Score != "" {
			kinds++
			st.Kind = KindScore
		}
		if st.Parallel != nil {
			kinds++
			st.Kind = KindParallel
		}
		if kinds != 1 {
			return fmt.Errorf("step %s: needs exactly one of agent+prompt, shell, gate, score or parallel", st.ID)
		}
		if st.Output != "" && st.Output != "text" && st.Output != "json" {
			return fmt.Errorf("step %s: output must be text or json", st.ID)
		}
		var err error
		switch st.Kind {
		case KindPrompt:
			if st.Agent == "" {
				return fmt.Errorf("step %s: prompt steps need an agent", st.ID)
			}
			if _, ok := p.Agents[st.Agent]; !ok {
				return fmt.Errorf("step %s: unknown agent %q", st.ID, st.Agent)
			}
			if (st.Prompt == "") == (st.PromptFile == "") {
				return fmt.Errorf("step %s: set exactly one of prompt or prompt_file", st.ID)
			}
			if st.PromptFile != "" {
				if _, e := os.Stat(filepath.Join(p.Dir, st.PromptFile)); e != nil {
					return fmt.Errorf("step %s: prompt_file: %w", st.ID, e)
				}
			}
			err = edge(st, "next", st.Next, false)
		case KindShell:
			err = edge(st, "next", st.Next, false)
		case KindParallel:
			if err = p.validateParallel(st); err == nil {
				err = edge(st, "next", st.Next, false)
			}
		case KindGate:
			if err = edge(st, "then", st.Then, true); err == nil {
				err = edge(st, "else", st.Else, true)
			}
		case KindScore:
			if st.Goal != "" {
				if _, _, e := ParseGoal(st.Goal); e != nil {
					return fmt.Errorf("step %s: %w", st.ID, e)
				}
			}
			for _, e := range []struct {
				f, t string
				req  bool
			}{{"then", st.Then, true}, {"else", st.Else, true}, {"regress", st.Regress, false}, {"plateau", st.Plateau, false}} {
				if err = edge(st, e.f, e.t, e.req); err != nil {
					break
				}
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// ParseGoal parses expressions like ">= 0.9" into an operator and threshold.
func ParseGoal(s string) (op string, v float64, err error) {
	s = strings.TrimSpace(s)
	for _, o := range []string{">=", "<=", "==", ">", "<"} {
		if strings.HasPrefix(s, o) {
			if _, err := fmt.Sscanf(strings.TrimSpace(s[len(o):]), "%g", &v); err != nil {
				return "", 0, fmt.Errorf("goal %q: bad number", s)
			}
			return o, v, nil
		}
	}
	return "", 0, fmt.Errorf("goal %q: must start with >=, <=, >, < or ==", s)
}

func strictUnmarshal(b []byte, v any) error {
	var n yaml.Node
	if err := yaml.Unmarshal(b, &n); err != nil {
		return err
	}
	if len(n.Content) == 0 {
		return nil
	}
	return decodeStrict(n.Content[0], v)
}

func decodeStrict(n *yaml.Node, v any) error {
	// Round-trip through a strict decoder so unknown keys are reported.
	b, err := yaml.Marshal(n)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	return dec.Decode(v)
}

func rel(base, p string) string {
	if r, err := filepath.Rel(base, p); err == nil {
		return r
	}
	return p
}
