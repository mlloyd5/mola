// Package config loads a mola project: mola.yaml (settings, agents, custom
// harnesses) plus every flow under flows/.
package config

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/mlloyd5/mola/internal/harness"
	"github.com/mlloyd5/mola/internal/secret"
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
	Tickets   Tickets
	Routes    []Route
	Repos     map[string]Repo // absolute paths
	Vendors   []string        // nil is the default (see vendors.go)
	Prices    map[string]Price
	Checks    map[string]Check
	Hooks     []ProjectHook

	written written
	loaded  map[string]string // files as Load read them, for Changed
	scripts []string          // that hooks and checks run, relative to Dir
	loose   []string          // and those that they run from the workdir, relative to that
	owner   *ownerState       // see settings.go; nil if not from Load
}

// Settings are project-wide knobs from mola.yaml.
type Settings struct {
	MeasurementLock string `yaml:"measurement_lock"`
	Workspace       struct {
		Backend     string `yaml:"backend"`
		Retention   string `yaml:"retention"`
		ProjectVars bool   `yaml:"project_vars"`
	} `yaml:"workspace"`
	Secrets struct {
		Allow []string `yaml:"allow"` // harmless text that looks like a secret, e.g. fixture keys
	} `yaml:"secrets"`
	Log          Log      `yaml:"log"`
	StateDir     string   `yaml:"state_dir"`     // default .mola
	PollInterval Duration `yaml:"poll_interval"` // default poll cadence for triggers without `every`
	Limits       Limits   `yaml:"limits"`        // defaults applied to every flow

	// What mola.yaml asks for. It counts only where it is stricter than the
	// owner's settings.yaml: SettingsNow says what holds.
	Asks OwnerSettings `yaml:",inline"`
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
	// Omitted from fingerprints when empty so existing agents keep theirs.
	Repos  []string         `yaml:"repos" json:",omitempty"` // repos this agent can use
	Policy `yaml:",inline"` // what this agent may do (see policy.go)

	// pool
	ByTask          bool      `yaml:"by_task"`
	Pool            []string  `yaml:"pool"`     // concrete agent names
	Strategy        string    `yaml:"strategy"` // thompson (default) | ucb | epsilon | round_robin
	Epsilon         float64   `yaml:"epsilon"`  // epsilon-greedy exploration rate
	Sticky          *bool     `yaml:"sticky"`   // default true: one arm per run
	Reward          string    `yaml:"reward"`
	RewardObjective string    `yaml:"reward_objective"`
	RewardRange     []float64 `yaml:"reward_range"`
	CostWeight      float64   `yaml:"cost_weight"` // reward -= cost_weight * arm cost (USD)
	MinPulls        int       `yaml:"min_pulls"`   // default 1
}

// HarnessDef declares a custom command harness. The prompt is sent on stdin;
// each command element is a template that can use {{.Model}}.
type HarnessDef struct {
	Command []string `yaml:"command"`
}

// Limits bound a single run of a flow. Zero means unlimited.
type Limits struct {
	ObjectiveGroup   string   `yaml:"objective_group"`
	ObjectiveFields  []string `yaml:"objective_fields"`
	MaxObjectiveRuns int      `yaml:"max_objective_runs"`
	MaxObjectiveCost float64  `yaml:"max_objective_cost_usd"`
	ReserveUSD       float64  `yaml:"reserve_usd"`
	MaxSteps         int      `yaml:"max_steps"`
	MaxCostUSD       float64  `yaml:"max_cost_usd"`
	MaxDuration      Duration `yaml:"max_duration"`
}

// check refuses what would otherwise count as unlimited.
func (l Limits) check() error {
	for _, v := range []struct {
		name  string
		value float64
	}{
		{"max_objective_runs", float64(l.MaxObjectiveRuns)}, {"max_objective_cost_usd", l.MaxObjectiveCost}, {"reserve_usd", l.ReserveUSD},
		{"max_steps", float64(l.MaxSteps)}, {"max_cost_usd", l.MaxCostUSD}, {"max_duration", float64(l.MaxDuration)},
	} {
		if v.value < 0 || math.IsNaN(v.value) || math.IsInf(v.value, 0) {
			return fmt.Errorf("limits.%s must be finite and not negative", v.name)
		}
	}
	return nil
}

func (l Limits) merge(def Limits) Limits {
	if l.ObjectiveGroup == "" {
		l.ObjectiveGroup = def.ObjectiveGroup
	}
	if l.ObjectiveFields == nil {
		l.ObjectiveFields = def.ObjectiveFields
	}
	if l.MaxObjectiveRuns == 0 {
		l.MaxObjectiveRuns = def.MaxObjectiveRuns
	}
	if l.MaxObjectiveCost == 0 {
		l.MaxObjectiveCost = def.MaxObjectiveCost
	}
	if l.ReserveUSD == 0 {
		l.ReserveUSD = def.ReserveUSD
	}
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
	Type     string   `yaml:"type"`     // manual | cron | script | github_pr | ticket | council
	Schedule string   `yaml:"schedule"` // cron expression (cron)
	Every    Duration `yaml:"every"`    // poll interval (script, github_pr, ticket)
	Command  string   `yaml:"command"`  // script trigger command, run via sh -c
	Repos    []string `yaml:"repos"`    // github_pr
	State    string   `yaml:"state"`    // github_pr: open | closed | merged | all (default open)
	Backfill bool     `yaml:"backfill"` // fire for existing items on first poll
}

// Flow is a graph of steps started by a trigger. Cycles are allowed; Limits
// and per-step MaxVisits keep loops bounded.
type Flow struct {
	TaskClass   string         `yaml:"task_class"`
	Constraints []string       `yaml:"constraints"`
	Holdout     bool           `yaml:"holdout"`
	Name        string         `yaml:"-"`
	Path        string         `yaml:"-"`
	Description string         `yaml:"description"`
	Trigger     Trigger        `yaml:"trigger"`
	Vars        map[string]any `yaml:"vars"`
	Start       string         `yaml:"start"`
	Limits      Limits         `yaml:"limits"`
	Memory      string         `yaml:"memory"` // on | off, as for agents
	Steps       []*Step        `yaml:"-"`
	byID        map[string]*Step
	written     map[string]any // the file's YAML, for CouncilHash
	digest      string         // of the file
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

// Step is one node of a flow. Exactly one of agent (+prompt), shell, gate,
// score, parallel or accept selects its kind.
type Step struct {
	ID   string `yaml:"-"`
	Kind string `yaml:"-"`

	// prompt
	Agent      string   `yaml:"agent"`
	Prompt     string   `yaml:"prompt"`      // inline template
	PromptFile string   `yaml:"prompt_file"` // template file, relative to project dir
	Workdir    string   `yaml:"workdir"`     // template; overrides the agent's workdir
	Repos      []string `yaml:"repos"`       // extra repos the agent can use

	// shell / gate / score: a command template run via sh -c in the project dir
	Shell string `yaml:"shell"`
	Gate  string `yaml:"gate"`
	Score string `yaml:"score"`

	// parallel: fan a prompt out to several branches (see parallel.go)
	Parallel *Parallel `yaml:"parallel"`

	// accept: verify the committed work (see accept.go)
	Accept *Accept `yaml:"accept"`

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

	Output      string   `yaml:"output"`       // text (default) | json | review (see review.go)
	ReviewInput string   `yaml:"review_input"` // template: the file to review, relative to project dir
	ReviewBase  string   `yaml:"review_base"`  // or template: a commit or branch; Mola writes the diff since then
	Fix         string   `yaml:"fix"`          // with output: review, the step that fixes what it found (see fix.go)
	Timeout     Duration `yaml:"timeout"`
	MaxVisits   int      `yaml:"max_visits"`

	StepHooks `yaml:",inline"` // prompt, parallel (see hooks.go)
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
	Tickets   Tickets               `yaml:"tickets"`
	Routes    []Route               `yaml:"routes"`
	Repos     map[string]Repo       `yaml:"repos"`
	Vendors   []string              `yaml:"vendors"`
	Prices    map[string]Price      `yaml:"prices"`
	Checks    map[string]Check      `yaml:"checks"`
	Hooks     []ProjectHook         `yaml:"hooks"`
}

// flowFile mirrors Flow but keeps steps as a node so their order survives.
type flowFile struct {
	Flow  `yaml:",inline"`
	Steps yaml.Node `yaml:"steps"`
}

// Secrets returns a scanner for the process environment, agent env values and
// common key formats.
func (p *Project) Secrets() *secret.Scanner {
	env := os.Environ()
	for _, name := range slices.Sorted(maps.Keys(p.Agents)) {
		agent := p.Agents[name].Env
		for _, k := range slices.Sorted(maps.Keys(agent)) {
			env = append(env, k+"="+agent[k])
		}
	}
	return secret.New(env, p.Settings.Secrets.Allow)
}

// SecretWarnings locates likely credentials in mola.yaml and the flow files,
// which are usually committed. It never repeats the value.
func (p *Project) SecretWarnings() ([]string, error) {
	files := []string{filepath.Join(p.Dir, "mola.yaml")}
	for _, name := range slices.Sorted(maps.Keys(p.Flows)) {
		files = append(files, p.Flows[name].Path)
	}
	scan := p.Secrets()
	var out []string
	for _, f := range files {
		b, err := os.ReadFile(f)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, found := range scan.Find(string(b)) {
			out = append(out, fmt.Sprintf("%s:%d: %s", rel(p.Dir, f), found.Line, found.Kind))
		}
	}
	return out, nil
}

// Load reads and validates the project rooted at dir.
func Load(dir string) (*Project, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(abs); errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("the directory %s doesn't exist; check -C, $MOLA_DIR or the list of mola projects", abs)
	}
	p := &Project{Dir: abs, Agents: map[string]Agent{}, Harnesses: map[string]HarnessDef{}, Flows: map[string]*Flow{}, loaded: map[string]string{}}

	var pf projectFile
	file := filepath.Join(abs, "mola.yaml")
	p.loaded[file] = ""
	if b, err := os.ReadFile(file); err == nil {
		p.loaded[file] = digest(b)
		if err := checkOwnerKeys(b); err != nil {
			return nil, err
		}
		if err := strictUnmarshal(b, &pf); err != nil {
			return nil, fmt.Errorf("mola.yaml: %w", err)
		}
		if err := pf.Settings.Asks.checkMerged(); err != nil {
			return nil, fmt.Errorf("mola.yaml: %w", err)
		}
		if err := yaml.Unmarshal(b, &p.written); err != nil {
			return nil, fmt.Errorf("mola.yaml: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	p.Settings, p.Tickets, p.Routes = pf.Settings, pf.Tickets, pf.Routes
	p.Vendors, p.Prices = pf.Vendors, pf.Prices
	p.Checks, p.Hooks = pf.Checks, pf.Hooks
	if err := p.loadRepos(pf.Repos); err != nil {
		return nil, err
	}
	if p.Tickets.ApproveLabel == "" {
		p.Tickets.ApproveLabel = "approved"
	}
	if p.Tickets.Prefix == "" {
		p.Tickets.Prefix = "t"
	}
	if !validPrefix.MatchString(p.Tickets.Prefix) {
		return nil, fmt.Errorf("tickets.prefix %q must be a lowercase letter followed by lowercase letters or digits", p.Tickets.Prefix)
	}
	if err := p.Tickets.checkSource(); err != nil {
		return nil, err
	}
	switch p.Settings.Workspace.Backend {
	case "":
		p.Settings.Workspace.Backend = workspace.Git
	case workspace.Git, workspace.Worktrunk:
	default:
		return nil, fmt.Errorf("unknown workspace backend %q (want git or worktrunk)", p.Settings.Workspace.Backend)
	}
	switch p.Settings.Workspace.Retention {
	case "", "keep-dirty", "all":
	default:
		return nil, fmt.Errorf("workspace.retention must be keep-dirty or all")
	}
	if path := p.Settings.MeasurementLock; path != "" && !filepath.IsAbs(path) {
		return nil, fmt.Errorf("measurement_lock must be an absolute path")
	}
	if p.Settings.Workspace.ProjectVars && p.Settings.Workspace.Backend != workspace.Worktrunk {
		return nil, fmt.Errorf("workspace.project_vars requires worktrunk")
	}
	if p.Settings.StateDir == "" {
		p.Settings.StateDir = ".mola"
	}
	if !filepath.IsAbs(p.Settings.StateDir) {
		p.Settings.StateDir = filepath.Join(abs, p.Settings.StateDir)
	}
	if p.Settings.PollInterval < 0 {
		return nil, fmt.Errorf("poll_interval must not be negative")
	}
	if p.Settings.PollInterval == 0 {
		p.Settings.PollInterval = Duration(time.Minute)
	}
	if err := p.Settings.Limits.check(); err != nil {
		return nil, fmt.Errorf("settings: %w", err)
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
		p.Flows[fl.Name], p.loaded[f] = fl, fl.digest
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	p.recordScripts()
	p.loadOwner()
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
	if err := yaml.Unmarshal(b, &fl.written); err != nil {
		return nil, err
	}
	fl.Path, fl.digest = path, digest(b)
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
		if id == "" || filepath.Base(id) != id || id == "." || id == ".." {
			return nil, fmt.Errorf("invalid step id %q", id)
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
		if err := p.checkRepos("agent "+name, a.Repos); err != nil {
			return err
		}
		if a.Timeout < 0 {
			return fmt.Errorf("agent %s: timeout must not be negative", name)
		}
		if a.Harness == "" {
			return fmt.Errorf("agent %s: harness is required", name)
		}
		if _, ok := p.Harnesses[a.Harness]; !ok && !harness.IsBuiltin(a.Harness) {
			return fmt.Errorf("agent %s: unknown harness %q", name, a.Harness)
		}
		if err := p.validatePolicy(a); err != nil {
			return fmt.Errorf("agent %s: %w", name, err)
		}
	}
	for name, h := range p.Harnesses {
		if len(h.Command) == 0 {
			return fmt.Errorf("harness %s: command is required", name)
		}
	}
	if err := p.checkVendors(); err != nil {
		return err
	}
	if err := p.checkPrices(); err != nil {
		return err
	}
	experiments := make(map[string]string)
	for _, fl := range p.Flows {
		if err := p.validateFlow(fl); err != nil {
			return fmt.Errorf("flow %s: %w", fl.Name, err)
		}
		for _, st := range fl.Steps {
			if st.Parallel == nil || st.Parallel.Experiment == "" {
				continue
			}
			name := st.Parallel.Experiment
			if owner, ok := experiments[name]; ok {
				return fmt.Errorf("experiment %q cannot be shared by %s and %s/%s", name, owner, fl.Name, st.ID)
			}
			experiments[name] = fl.Name + "/" + st.ID
		}
	}
	if err := p.validateHooks(); err != nil {
		return err
	}
	return p.validateRoutes()
}

func (p *Project) validateFlow(fl *Flow) error {
	l := fl.Limits
	if err := l.check(); err != nil {
		return err
	}
	if l.ObjectiveGroup != "" && (len(l.ObjectiveFields) == 0 || !experimentName.MatchString(l.ObjectiveGroup)) {
		return fmt.Errorf("objective_group needs a stable name and objective_fields")
	}
	for _, key := range l.ObjectiveFields {
		if strings.TrimSpace(key) == "" {
			return fmt.Errorf("empty objective key")
		}
	}
	if (len(l.ObjectiveFields) > 0) != (l.MaxObjectiveRuns > 0 || l.MaxObjectiveCost > 0) {
		return fmt.Errorf("objective_fields require max_objective_runs or max_objective_cost_usd and vice versa")
	}
	if (l.MaxObjectiveCost > 0) != (l.ReserveUSD > 0) || l.ReserveUSD > l.MaxObjectiveCost {
		return fmt.Errorf("max_objective_cost_usd requires a positive reserve_usd within the limit")
	}
	if err := checkMemory(fl.Memory); err != nil {
		return err
	}
	if fl.Trigger.Every < 0 {
		return fmt.Errorf("trigger: every must not be negative")
	}
	switch fl.Trigger.Type {
	case "manual", TriggerTicket, TriggerCouncil:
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
		if st.Timeout < 0 || st.MaxVisits < 0 || st.Patience < 0 {
			return fmt.Errorf("step %s: timeout, max_visits and patience must not be negative", st.ID)
		}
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
		if st.Accept != nil {
			kinds++
			st.Kind = KindAccept
		}
		if fl.TaskClass == "" {
			names := []string{st.Agent}
			if pa := st.Parallel; pa != nil {
				names = append(names, pa.Agent, pa.Judge)
				for _, b := range pa.Branches {
					names = append(names, b.Agent)
				}
			}
			for _, name := range names {
				if p.Agents[name].ByTask {
					return fmt.Errorf("pool %s: by_task requires task_class", name)
				}
			}
		}
		if kinds != 1 {
			return fmt.Errorf("step %s: needs exactly one of agent+prompt, shell, gate, score, parallel or accept", st.ID)
		}
		if len(st.Repos) > 0 && st.Kind != KindPrompt {
			return fmt.Errorf("step %s: repos only apply to prompt steps (parallel steps set parallel.repos)", st.ID)
		}
		if err := p.checkRepos("step "+st.ID, st.Repos); err != nil {
			return err
		}
		if st.Output != "" && st.Output != "text" && st.Output != "json" && st.Output != OutputReview {
			return fmt.Errorf("step %s: output must be text, json or review", st.ID)
		}
		var err error
		switch st.Kind {
		case KindPrompt:
			if st.Agent == "" {
				return fmt.Errorf("step %s: prompt steps need an agent", st.ID)
			}
			if r := p.Agents[st.Agent].Reward; r == RewardWinner || DecisionReward(r) {
				return fmt.Errorf("step %s: %s reward requires a competition", st.ID, r)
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
			if fl.Holdout && st.Parallel.Experiment != "" {
				return fmt.Errorf("step %s: holdout flows cannot advance experiments", st.ID)
			}
			if err = p.validateParallel(st); err == nil {
				err = edge(st, "next", st.Next, false)
			}
			if err == nil && st.Else != "" && st.Parallel.Quorum == 0 {
				err = fmt.Errorf("step %s: parallel: else requires quorum", st.ID)
			}
			if err == nil {
				err = edge(st, "else", st.Else, false)
			}
		case KindAccept:
			err = p.validateAccept(fl, st)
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
		if err == nil {
			err = p.checkReview(st)
		}
		if err != nil {
			return err
		}
	}
	return fl.checkFixes()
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
