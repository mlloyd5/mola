package config

import (
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/mlloyd5/mola/internal/harness"
	"github.com/mlloyd5/mola/internal/workspace"
)

// Policy is what an agent may do. Every field is optional, and one that isn't
// set changes nothing: no flag is passed and nothing is checked. Empty fields
// are left out of the agent's fingerprint, so older ones stay valid.
type Policy struct {
	Access   string      `yaml:"access" json:",omitempty"`   // none | read | edit | full
	Commands []string    `yaml:"commands" json:",omitempty"` // shell commands it may run, with access: edit
	Limits   AgentLimits `yaml:"limits" json:",omitzero"`    // for one call
	Isolate  *bool       `yaml:"isolate" json:",omitempty"`  // default true for none and read
	Effort   string      `yaml:"effort" json:",omitempty"`
	Protect  []string    `yaml:"protect" json:",omitempty"`  // files it may not change
	EnvPass  []string    `yaml:"env_pass" json:",omitempty"` // other vendors' credentials it may see
	Memory   string      `yaml:"memory" json:",omitempty"`   // on | off
}

// AgentLimits bound one call. The agent's timeout is a separate field.
type AgentLimits struct {
	Turns *int     `yaml:"turns" json:",omitempty"`
	USD   *float64 `yaml:"usd" json:",omitempty"`
}

// ReadOnly reports whether the agent may change nothing at all.
func (p Policy) ReadOnly() bool {
	return p.Access == harness.AccessNone || p.Access == harness.AccessRead
}

// Checked reports whether Mola compares the workspace after each call.
func (p Policy) Checked() bool { return p.Access != "" || len(p.Protect) > 0 }

// Isolated reports whether the agent runs without the user's and the
// repository's own CLI settings.
func (p Policy) Isolated() bool {
	if p.Isolate != nil {
		return *p.Isolate
	}
	return p.ReadOnly()
}

// MemoryOff reports whether memory is turned off. Off wins over on: a flow
// that measures something must not be undone by an agent it happens to use.
func MemoryOff(fl, agent string) bool { return fl == "off" || agent == "off" }

// ForHarness returns the part that the agent's CLI has to enforce.
func (p Policy) ForHarness() harness.Policy {
	out := harness.Policy{Access: p.Access, Commands: p.Commands, Isolate: p.Isolated(), Effort: p.Effort}
	if p.Limits.Turns != nil {
		out.Turns = *p.Limits.Turns
	}
	if p.Limits.USD != nil {
		out.USD = *p.Limits.USD
	}
	return out
}

// Harness returns the adapter that runs the agent.
func (p *Project) Harness(name string) (harness.Harness, error) {
	custom := map[string][]string{}
	for k, v := range p.Harnesses {
		custom[k] = v.Command
	}
	return harness.New(name, custom)
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (p *Project) validatePolicy(a Agent) error {
	if !slices.Contains([]string{"", harness.AccessNone, harness.AccessRead, harness.AccessEdit, harness.AccessFull}, a.Access) {
		return fmt.Errorf("access must be none, read, edit or full, not %q", a.Access)
	}
	if len(a.Commands) > 0 && a.Access != harness.AccessEdit {
		return fmt.Errorf("commands only apply to access: edit")
	}
	for _, c := range a.Commands {
		// The CLI reads each one as Bash(<pattern>).
		if strings.TrimSpace(c) == "" || strings.ContainsAny(c, "()\n\r") {
			return fmt.Errorf("commands: %q must be one command pattern without parentheses, such as \"go test *\"", c)
		}
	}
	if t := a.Limits.Turns; t != nil && *t < 1 {
		return fmt.Errorf("limits.turns must be at least 1")
	}
	if c := a.Limits.USD; c != nil && (!(*c > 0) || math.IsInf(*c, 0)) {
		return fmt.Errorf("limits.usd must be more than 0")
	}
	for _, pattern := range a.Protect {
		if err := checkPattern(pattern); err != nil {
			return err
		}
	}
	if len(a.EnvPass) > 0 && a.Access == "" {
		return fmt.Errorf("env_pass needs access: without it the agent already sees every variable")
	}
	for _, name := range a.EnvPass {
		if !envName.MatchString(name) {
			return fmt.Errorf("env_pass: %q is not a variable name", name)
		}
	}
	if err := checkMemory(a.Memory); err != nil {
		return err
	}
	return p.checkHarness(a)
}

// checkPattern refuses what could never match a file, which would leave it
// silently unprotected.
func checkPattern(pattern string) error {
	if pattern == "" || strings.TrimSpace(pattern) != pattern || strings.ContainsAny(pattern, "\x00\n") ||
		filepath.IsAbs(pattern) || slices.Contains(strings.Split(pattern, "/"), "..") || strings.HasPrefix(pattern, "./") {
		return fmt.Errorf("protect: %q must be a pattern relative to the workdir, such as \"**/*_test.go\"", pattern)
	}
	return nil
}

func checkMemory(v string) error {
	if v != "" && v != "on" && v != "off" {
		return fmt.Errorf("memory must be on or off, not %q", v)
	}
	return nil
}

// checkHarness refuses a limit that the agent's CLI can't express, and any
// args that would undo one.
func (p *Project) checkHarness(a Agent) error {
	h, err := p.Harness(a.Harness)
	if err != nil {
		return err
	}
	fields := [][2]string{}
	add := func(set bool, field, value string) {
		if set {
			fields = append(fields, [2]string{field, value})
		}
	}
	add(a.Access != "", "access", a.Access)
	add(len(a.Commands) > 0, "commands", strings.Join(a.Commands, ", "))
	if t := a.Limits.Turns; t != nil {
		add(true, "limits.turns", strconv.Itoa(*t))
	}
	if c := a.Limits.USD; c != nil {
		add(true, "limits.usd", strconv.FormatFloat(*c, 'f', -1, 64))
	}
	add(a.Isolate != nil || a.Isolated(), "isolate", strconv.FormatBool(a.Isolated()))
	add(a.Effort != "", "effort", a.Effort)
	for _, f := range fields {
		if err := harness.Supports(h, f[0], f[1]); err != nil {
			return fmt.Errorf("harness %s can't enforce %s: %s: %w", a.Harness, f[0], f[1], err)
		}
	}
	if c, ok := h.(harness.ModelChecker); ok {
		if err := c.CheckModel(a.Model); err != nil {
			return fmt.Errorf("harness %s: %w", a.Harness, err)
		}
	}
	if l, ok := h.(harness.Limiter); ok {
		return l.Conflict(a.ForHarness(), a.Args, a.Env)
	}
	return nil
}

// ControlFiles are the files and directories that decide what Mola runs,
// relative to the project directory. No agent with access set may change them.
func (p *Project) ControlFiles() []string {
	out := []string{"mola.yaml", "flows"}
	add := func(file string) {
		if file == "" {
			return
		}
		// As the engine reads it: "/x" is in the project directory too.
		if rel, err := filepath.Rel(p.Dir, filepath.Join(p.Dir, file)); err == nil && !slices.Contains(out, rel) {
			out = append(out, rel)
		}
	}
	for _, fl := range p.Flows {
		for _, st := range fl.Steps {
			add(st.PromptFile)
			if st.Parallel != nil {
				add(st.Parallel.PromptFile)
				for _, b := range st.Parallel.Branches {
					add(b.PromptFile)
				}
			}
		}
	}
	for _, script := range p.scripts {
		add(script)
	}
	slices.Sort(out)
	return out
}

// members returns the concrete agents that a name can stand for.
func (p *Project) members(name string) []string {
	if a := p.Agents[name]; a.IsPool() {
		return a.Pool
	}
	return []string{name}
}

// FlowAgents lists the concrete agents that a run of fl may call.
func (p *Project) FlowAgents(fl *Flow) []string {
	var out []string
	named, _ := fl.uses()
	for _, name := range named {
		for _, m := range p.members(name) {
			if !slices.Contains(out, m) {
				out = append(out, m)
			}
		}
	}
	return out
}

// StepNeed adds up what the calls of one visit to st reserve of the daily cap:
// all branches and the judge. reserve says it for an agent; of a pool, the
// dearest member counts.
func (p *Project) StepNeed(st *Step, reserve func(agent string) float64) float64 {
	call := func(name string) (usd float64) {
		if name == "" {
			return 0
		}
		for _, m := range p.members(name) {
			usd = max(usd, reserve(m))
		}
		return usd
	}
	if st.Parallel == nil {
		return call(st.Agent)
	}
	sum := call(st.Parallel.Judge)
	for _, b := range st.Parallel.Resolved() {
		sum += call(b.Agent)
	}
	return sum
}

// writes reports whether an agent could change files. Only one that Mola knows
// to be read-only, or that does nothing, can't.
func (p *Project) writes(name string) bool {
	a := p.Agents[name]
	_, custom := p.Harnesses[a.Harness]
	return !a.ReadOnly() && (a.Harness != "echo" || custom)
}

// branchWorkdir returns the workdir template of a parallel branch.
func (p *Project) branchWorkdir(b Branch) string {
	wd := b.Workdir
	if wd == "" {
		wd = p.Agents[b.Agent].Workdir // of the pool, not of the member it picks
	}
	return filepath.Clean(strings.TrimSpace(wd))
}

// blames reports whether a change in dir could count against an agent that
// works in watched. Everything in its checkout does if whole is set, as for a
// read-only agent.
func blames(watched, dir string, whole bool) bool {
	if whole {
		watched = workspace.Top(watched)
	}
	return workspace.Within(watched, dir) || workspace.Within(dir, watched)
}

// checkSharedWorkdir refuses branches that share a directory if one is checked
// and another can write: Mola couldn't tell whose change it found. Reviewers
// all have to leave it alone, so there a change counts against every one.
func (p *Project) checkSharedWorkdir(st *Step) error {
	if st.Parallel.Worktree || st.Output == OutputReview {
		return nil
	}
	type run struct {
		branch  int
		agent   string
		workdir string
	}
	var runs []run
	for i, b := range st.Parallel.Resolved() {
		wd := p.branchWorkdir(b)
		if strings.Contains(wd, ".Branch") {
			continue // a directory for each branch
		}
		for _, m := range p.members(b.Agent) {
			runs = append(runs, run{i, m, wd})
		}
	}
	shared := func(a, b run) bool {
		dirA, dirB := p.literalDir(a.workdir), p.literalDir(b.workdir)
		if dirA == "" || dirB == "" { // known only when it runs
			return a.workdir == b.workdir
		}
		return blames(dirA, dirB, p.Agents[a.agent].ReadOnly())
	}
	for _, a := range runs {
		for _, b := range runs {
			if a.branch != b.branch && p.Agents[a.agent].Checked() && p.writes(b.agent) && shared(a, b) {
				return fmt.Errorf("step %s: parallel branches %d (%s) and %d (%s) work in the same place, so Mola couldn't tell which of them changed it; set worktree: true",
					st.ID, a.branch, a.agent, b.branch, b.agent)
			}
		}
	}
	return nil
}

// Use is one place where a flow runs a concrete agent.
type Use struct {
	Flow, Step, Agent string
	Dir               string // empty if the workdir depends on the run
	Worktree          bool   // in a new worktree of Dir
	Review            bool   // as a reviewer, which must not change anything
}

// Uses lists where flows run agents.
func (p *Project) Uses() []Use {
	var out []Use
	for _, name := range slices.Sorted(maps.Keys(p.Flows)) {
		for _, st := range p.Flows[name].Steps {
			add := func(agent, workdir string, worktree bool) {
				for _, m := range p.members(agent) {
					wd := workdir
					if wd == "" {
						wd = p.Agents[m].Workdir
					}
					out = append(out, Use{name, st.ID, m, p.literalDir(wd), worktree, st.Output == OutputReview})
				}
			}
			switch {
			case st.Agent != "":
				add(st.Agent, st.Workdir, false)
			case st.Parallel != nil:
				for _, b := range st.Parallel.Resolved() {
					add(b.Agent, p.branchWorkdir(b), st.Parallel.Worktree)
				}
				if st.Parallel.Judge != "" {
					add(st.Parallel.Judge, "", false)
				}
			}
		}
	}
	return out
}

// CallDirs returns where a call by the agent runs and the repos it gets, if the
// step adds nothing. workdir is empty if it depends on the run.
func (p *Project) CallDirs(a Agent) (workdir string, dirs, write []string) {
	for _, name := range a.Repos {
		dirs = append(dirs, p.Repos[name].Path)
		if p.Repos[name].Write && !a.ReadOnly() {
			write = append(write, p.Repos[name].Path)
		}
	}
	return p.literalDir(a.Workdir), dirs, write
}

// literalDir resolves a workdir that isn't a template.
func (p *Project) literalDir(wd string) string {
	if wd = strings.TrimSpace(wd); strings.Contains(wd, "{{") {
		return ""
	}
	if strings.HasPrefix(wd, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			wd = filepath.Join(home, wd[2:])
		}
	}
	if !filepath.IsAbs(wd) {
		wd = filepath.Join(p.Dir, wd)
	}
	return filepath.Clean(wd)
}

// SharedWorkdirWarnings lists flows that mola serve can run at the same time
// where one agent's changes would count against another. Flows with a manual
// trigger aren't covered: someone chooses when to start those.
func (p *Project) SharedWorkdirWarnings() []string {
	uses := slices.DeleteFunc(p.Uses(), func(u Use) bool {
		return u.Dir == "" || p.Flows[u.Flow].Trigger.Type == "manual"
	})
	// One line for all calls that the same others can spoil.
	var by []string
	watchers, writers := map[string][]Use{}, map[string][]Use{}
	for _, a := range uses {
		watched := p.watched(a)
		var others []Use
		for _, b := range uses {
			if watched != "" && a.Flow != b.Flow && !b.Worktree && p.writes(b.Agent) && blames(watched, b.Dir, true) {
				others = append(others, b)
			}
		}
		if len(others) == 0 {
			continue
		}
		key, _ := places(others)
		if writers[key] == nil {
			by = append(by, key)
		}
		watchers[key], writers[key] = append(watchers[key], a), others
	}
	var out []string
	for _, key := range by {
		who, whose := places(watchers[key])
		_, others := places(writers[key])
		out = append(out, fmt.Sprintf("%s may run while %s changes the same checkout, which would count as a change by %s; run %s in worktrees", who, key, whose, others))
	}
	return out
}

// places names uses by step, such as "size/vote (a, b) or fix/work (c)", and
// all their agents.
func places(uses []Use) (steps, agents string) {
	var ids, names []string
	in := map[string][]string{}
	for _, u := range uses {
		id := u.Flow + "/" + u.Step
		if in[id] == nil {
			ids = append(ids, id)
		}
		if !slices.Contains(in[id], u.Agent) {
			in[id] = append(in[id], u.Agent)
		}
		if !slices.Contains(names, u.Agent) {
			names = append(names, u.Agent)
		}
	}
	for i, id := range ids {
		ids[i] = fmt.Sprintf("%s (%s)", id, strings.Join(in[id], ", "))
	}
	return strings.Join(ids, " or "), strings.Join(names, ", ")
}

// watched is a directory whose checkout must not change while u runs, or empty.
func (p *Project) watched(u Use) string {
	switch a := p.Agents[u.Agent]; {
	case a.ReadOnly() && !u.Worktree:
		return u.Dir
	case a.Access == harness.AccessEdit && u.Worktree:
		return p.Dir
	}
	return ""
}
