package config

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/mlloyd5/mola/internal/harness"
)

// When a hook runs.
const (
	Before = "before"
	After  = "after"
)

// DefaultHookTimeout applies to a hook if neither it nor its check has one.
const DefaultHookTimeout = Duration(10 * time.Minute)

// maxRetries bounds how often one hook can send a step back.
const maxRetries = 5

// Check is a command with a name, for hooks to run.
type Check struct {
	Run     string   `yaml:"run"`
	Timeout Duration `yaml:"timeout"`
}

// Hook is a command of the project's that Mola runs around an agent call.
type Hook struct {
	Name    string   `yaml:"name"`  // default: the check's name
	Run     string   `yaml:"run"`   // via sh -c in the call's workdir; not a template
	Check   string   `yaml:"check"` // or the name of a check; a template
	Timeout Duration `yaml:"timeout"`
	Retries int      `yaml:"retries"` // after: how often a refusal repeats the step
}

// ProjectHook applies to every agent call that matches, in all flows.
type ProjectHook struct {
	Hook     `yaml:",inline"`
	On       string    `yaml:"on"` // before | after
	Match    HookMatch `yaml:"match"`
	Optional bool      `yaml:"optional"` // steps may skip it
}

// HookMatch selects agent calls. Every field that is set must hold.
type HookMatch struct {
	Agent  List[string] `yaml:"agent"` // any of these agents or pools
	Access List[string] `yaml:"access"`
}

// StepHooks are the hook keys of a prompt or parallel step.
type StepHooks struct {
	Before    []Hook   `yaml:"before"`
	After     []Hook   `yaml:"after"`
	SkipHooks []string `yaml:"skip_hooks"` // optional project hooks
}

// HookUse is a hook as it applies to one call.
type HookUse struct {
	Hook
	On    string
	Level string // project | step
}

// HooksFor lists the hooks around a call by agent in step st, in the order
// they run. name is what the flow calls the agent, which can be a pool. A
// judge gets only the project's hooks: the step's are about its branches.
func (p *Project) HooksFor(st *Step, name, agent string, judge bool) []HookUse {
	var out []HookUse
	for _, on := range []string{Before, After} {
		for _, h := range p.Hooks {
			if h.On == on && !slices.Contains(st.SkipHooks, h.Name) && h.Match.holds(name, agent, p.Agents[agent].Access) {
				out = append(out, HookUse{h.Hook, on, "project"})
			}
		}
		own := st.Before
		if on == After {
			own = st.After
		}
		if judge {
			own = nil
		}
		for _, h := range own {
			out = append(out, HookUse{h, on, "step"})
		}
	}
	return out
}

func (m HookMatch) holds(name, agent, access string) bool {
	return (len(m.Agent) == 0 || slices.Contains(m.Agent, name) || slices.Contains(m.Agent, agent)) &&
		(len(m.Access) == 0 || slices.Contains(m.Access, access))
}

// HookPlan is what runs around the calls of one agent in one step.
type HookPlan struct {
	Step, Agent string
	Judge       bool
	Hooks       []HookUse
}

// HookPlans covers every agent call of a flow, with or without hooks.
func (p *Project) HookPlans(fl *Flow) []HookPlan {
	var out []HookPlan
	for _, st := range fl.Steps {
		add := func(name string, judge bool) {
			if name == "" {
				return
			}
			for _, m := range p.members(name) {
				plan := HookPlan{st.ID, m, judge, p.HooksFor(st, name, m, judge)}
				// A pool and one of its members can both be in a parallel step.
				if !slices.ContainsFunc(out, func(h HookPlan) bool { return reflect.DeepEqual(h, plan) }) {
					out = append(out, plan)
				}
			}
		}
		add(st.Agent, false)
		if st.Parallel == nil {
			continue
		}
		for _, b := range st.Parallel.Resolved() {
			add(b.Agent, false)
		}
		add(st.Parallel.Judge, true)
	}
	return out
}

// HookCommand returns what a hook runs, and for how long. check is the hook's
// check after its template was filled in.
func (p *Project) HookCommand(h Hook, check string) (string, time.Duration, error) {
	run, timeout := h.Run, h.Timeout
	if run == "" {
		c, ok := p.Checks[check]
		if !ok {
			return "", 0, fmt.Errorf("unknown check %q; mola.yaml defines %s", check, cmp.Or(strings.Join(slices.Sorted(maps.Keys(p.Checks)), ", "), "none"))
		}
		run, timeout = c.Run, cmp.Or(timeout, c.Timeout)
	}
	path, rest, err := hookScript(run)
	if err != nil {
		return "", 0, err
	}
	if path != "" {
		run = shellQuote(filepath.Join(p.Dir, path)) + rest
	}
	return run, cmp.Or(timeout, DefaultHookTimeout).D(), nil
}

var assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// hookScript splits a command that starts with a relative path, after any
// comments. A hook works
// where the agent did, so without this it would run the agent's own copy of
// the script. Other commands give an empty path.
func hookScript(run string) (path, rest string, err error) {
	run = strings.TrimSpace(run)
	for strings.HasPrefix(run, "#") { // a comment, or a #!/bin/sh
		_, run, _ = strings.Cut(run, "\n")
		run = strings.TrimSpace(run)
	}
	word := run
	if i := strings.IndexAny(run, " \t\n;|&<>()"); i >= 0 {
		word, rest = run[:i], run[i:]
	}
	if !strings.Contains(word, "/") || assignment.MatchString(word) {
		return "", "", nil
	}
	if first := strings.TrimLeft(word, `"'`); strings.HasPrefix(first, "/") || strings.HasPrefix(first, "$") || strings.HasPrefix(word, "~/") {
		return "", "", nil
	}
	if strings.ContainsAny(word, "\"'\\$`*?[]{}~") {
		return "", "", fmt.Errorf("run: can't tell which script %s is; start with a plain path such as ./scripts/check.sh, or with \"$MOLA_PROJECT/...\"", word)
	}
	return filepath.Clean(word), rest, nil
}

func shellQuote(s string) string {
	if !strings.ContainsAny(s, " \t\n*'\"$()\\;&|<>?[]{}~#`!") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// hookRun is one command written in the YAML, and where.
type hookRun struct{ where, run string }

func (p *Project) hookRuns() []hookRun {
	var out []hookRun
	add := func(where, run string) {
		if run != "" {
			out = append(out, hookRun{where, run})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Checks)) {
		add("check "+name, p.Checks[name].Run)
	}
	for _, h := range p.Hooks {
		add("hook "+h.Name, h.Run)
	}
	for _, name := range slices.Sorted(maps.Keys(p.Flows)) {
		for _, st := range p.Flows[name].Steps {
			for _, h := range slices.Concat(st.Before, st.After) {
				add(fmt.Sprintf("%s/%s: hook %s", name, st.ID, h.Name), h.Run)
			}
		}
	}
	return out
}

// fingerprint names a file's content, "" if it can't be read.
func fingerprint(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return digest(b)
}

func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

// recordScripts completes what Load read, for Changed. The list is made once:
// an agent that removes a script must not take it off the list.
func (p *Project) recordScripts() {
	for _, r := range p.hookRuns() {
		for _, path := range p.scriptsIn(r.run) {
			if !slices.Contains(p.scripts, path) {
				p.scripts = append(p.scripts, path)
			}
			path = filepath.Join(p.Dir, path)
			p.loaded[path] = fingerprint(path)
		}
		for _, w := range p.agentScripts(r.run) {
			if !slices.Contains(p.loose, w.text) {
				p.loose = append(p.loose, w.text)
			}
		}
	}
}

// WorkdirScripts are the scripts and directories of the project that hooks and
// checks seem to run by a path relative to the workdir, as in sh scripts/x.sh.
// They are the workdir's own copies, so work there can change them. HookWarnings
// names them.
func (p *Project) WorkdirScripts() []string { return p.loose }

// Changed lists the files that decide what fl's hooks do and are no longer as
// Load found them: mola.yaml, the flow's own file, and the scripts of hooks
// and checks. Hooks are there to check an agent, which may be able to write
// all of them. A flow without hooks has none.
func (p *Project) Changed(fl *Flow) []string {
	if !slices.ContainsFunc(p.HookPlans(fl), func(h HookPlan) bool { return len(h.Hooks) > 0 }) {
		return nil
	}
	return p.Stale(fl)
}

// Stale is Changed for any flow: what p says about fl, such as its limits, may
// not be what a Mola started now would do.
func (p *Project) Stale(fl *Flow) []string {
	files := []string{filepath.Join(p.Dir, "mola.yaml"), fl.Path}
	for _, path := range p.scripts {
		files = append(files, filepath.Join(p.Dir, path))
	}
	var out []string
	for _, f := range files {
		if was, ok := p.loaded[f]; ok && was != fingerprint(f) {
			out = append(out, rel(p.Dir, f))
		}
	}
	slices.Sort(out)
	return out
}

func (p *Project) validateHooks() error {
	for _, name := range slices.Sorted(maps.Keys(p.Checks)) {
		c := p.Checks[name]
		if !experimentName.MatchString(name) {
			return fmt.Errorf("check %q: use only letters, digits, dots, dashes and underscores in the name", name)
		}
		if strings.TrimSpace(c.Run) == "" {
			return fmt.Errorf("check %s: run is required", name)
		}
		if err := checkHookRun(c.Run, c.Timeout); err != nil {
			return fmt.Errorf("check %s: %w", name, err)
		}
	}
	project := map[string]ProjectHook{}
	for i := range p.Hooks {
		h := &p.Hooks[i]
		if err := p.validateHook(&h.Hook, h.On); err != nil {
			return err
		}
		if err := p.validateMatch(h.Match); err != nil {
			return fmt.Errorf("hook %s: match: %w", h.Name, err)
		}
		if _, dup := project[h.Name]; dup {
			return fmt.Errorf("two hooks named %s in mola.yaml; give one another name", h.Name)
		}
		project[h.Name] = *h
	}
	for _, name := range slices.Sorted(maps.Keys(p.Flows)) {
		fl := p.Flows[name]
		for _, st := range fl.Steps {
			if err := p.validateStepHooks(st, project); err != nil {
				return fmt.Errorf("flow %s: step %s: %w", name, st.ID, err)
			}
		}
		if err := p.checkVisits(fl); err != nil {
			return fmt.Errorf("flow %s: %w", name, err)
		}
	}
	return nil
}

func (p *Project) validateStepHooks(st *Step, project map[string]ProjectHook) error {
	if len(st.Before)+len(st.After)+len(st.SkipHooks) > 0 && st.Kind != KindPrompt && st.Kind != KindParallel {
		return fmt.Errorf("before, after and skip_hooks only apply to prompt and parallel steps")
	}
	for _, name := range st.SkipHooks {
		h, ok := project[name]
		if !ok {
			return fmt.Errorf("skip_hooks: unknown hook %q", name)
		}
		if !h.Optional {
			return fmt.Errorf("skip_hooks: hook %s is not marked optional in mola.yaml", name)
		}
	}
	seen := map[string]bool{}
	for _, on := range []string{Before, After} {
		own := st.Before
		if on == After {
			own = st.After
		}
		for i := range own {
			h := &own[i]
			if err := p.validateHook(h, on); err != nil {
				return err
			}
			if _, dup := project[h.Name]; dup || seen[h.Name] {
				return fmt.Errorf("two hooks named %s; give this one its own name", h.Name)
			}
			seen[h.Name] = true
			if h.Retries > 0 && st.Kind == KindParallel {
				return fmt.Errorf("hook %s: no retries in a parallel step: a refused branch is a failed candidate", h.Name)
			}
		}
	}
	return nil
}

// validateHook checks a hook and names it after its check if it has no name.
func (p *Project) validateHook(h *Hook, on string) error {
	filled := strings.Contains(h.Check, "{{")
	if h.Name == "" && !filled {
		h.Name = h.Check
	}
	if h.Name == "" {
		return fmt.Errorf("hook %q needs a name", h.Run+h.Check)
	}
	if !experimentName.MatchString(h.Name) {
		return fmt.Errorf("hook %q: use only letters, digits, dots, dashes and underscores in the name", h.Name)
	}
	fail := func(format string, args ...any) error {
		return fmt.Errorf("hook "+h.Name+": "+format, args...)
	}
	if on != Before && on != After {
		return fail("on must be before or after, not %q", on)
	}
	if (strings.TrimSpace(h.Run) == "") == (h.Check == "") {
		return fail("needs exactly one of run or check")
	}
	if filled {
		// Otherwise it would fail only after the agent was paid.
		if _, err := template.New(h.Name).Funcs(TemplateFuncs).Parse(h.Check); err != nil {
			return fail("check: %w", err)
		}
	}
	if _, ok := p.Checks[h.Check]; h.Check != "" && !filled && !ok {
		return fail("unknown check %q", h.Check)
	}
	if h.Retries < 0 || h.Retries > maxRetries {
		return fail("retries must be between 0 and %d", maxRetries)
	}
	if h.Retries > 0 && on == Before {
		return fail("retries only apply to after: a before hook that fails stops the call")
	}
	if err := checkHookRun(h.Run, h.Timeout); err != nil {
		return fail("%w", err)
	}
	return nil
}

// flowData finds a command that expects to be filled in like a shell step's.
// Other tools have templates too, such as docker's {{.State.Running}}, so it
// wants a whole field name of a Context at the start of its chain.
var flowData = regexp.MustCompile(`\{\{([^}]*[^\w)\]}])?\.(Event|EventID|Steps|Last|Vars|Repos|RunID|RunDir|Flow|Iteration|Branch)\b`)

func checkHookRun(run string, timeout Duration) error {
	if timeout < 0 {
		return fmt.Errorf("timeout must not be negative")
	}
	if flowData.MatchString(run) {
		return fmt.Errorf("run is not a template; read $MOLA_EVENT_FILE, $MOLA_OUTPUT_FILE and the other MOLA_ variables instead")
	}
	_, _, err := hookScript(run)
	return err
}

func (p *Project) validateMatch(m HookMatch) error {
	for _, name := range m.Agent {
		if _, ok := p.Agents[name]; !ok {
			return fmt.Errorf("unknown agent %q", name)
		}
	}
	for _, a := range m.Access {
		if !slices.Contains([]string{harness.AccessNone, harness.AccessRead, harness.AccessEdit, harness.AccessFull}, a) {
			return fmt.Errorf("access must be none, read, edit or full, not %q", a)
		}
	}
	return nil
}

// checkVisits refuses a max_visits that would end the run before a hook has
// used its retries.
func (p *Project) checkVisits(fl *Flow) error {
	for _, plan := range p.HookPlans(fl) {
		st := fl.Step(plan.Step)
		if st.Kind != KindPrompt || st.MaxVisits == 0 {
			continue
		}
		for _, h := range plan.Hooks {
			if st.MaxVisits < 1+h.Retries {
				return fmt.Errorf("step %s: max_visits %d leaves no room for %d retries of hook %s; set at least %d", st.ID, st.MaxVisits, h.Retries, h.Name, 1+h.Retries)
			}
		}
	}
	return nil
}

// ownDir finds a script that works out where it is itself.
var ownDir = regexp.MustCompile(`dirname[^\n]{0,20}\$\{?(0|BASH_SOURCE)|\$\{(0|BASH_SOURCE(\[0\])?)%|=\$0\b`)

// HookWarnings lists hooks and checks that would do something else than they
// seem to.
func (p *Project) HookWarnings() []string {
	elsewhere := slices.ContainsFunc(p.Uses(), func(u Use) bool { return u.Worktree || u.Dir != p.Dir })
	var out []string
	for _, r := range p.hookRuns() {
		for _, path := range p.scriptsIn(r.run) {
			b, err := os.ReadFile(filepath.Join(p.Dir, path))
			switch {
			case err != nil:
				out = append(out, fmt.Sprintf("%s: %s doesn't exist or can't be read, so the calls it checks will fail", r.where, path))
			case elsewhere && ownDir.Match(b) && !strings.Contains(r.run, "MOLA_WORKDIR"):
				out = append(out, fmt.Sprintf("%s: %s finds its own directory, which is in the project, not where an agent in a worktree or another workdir works; use the current directory or $MOLA_WORKDIR", r.where, path))
			}
		}
		for _, what := range p.unsureScripts(r.run) {
			out = append(out, fmt.Sprintf("%s: can't tell %s, so a change to it during a run won't be noticed; see \"If the files change\" in docs/hooks.md", r.where, what))
		}
		for _, w := range p.agentScripts(r.run) {
			verb, advice := "runs", fmt.Sprintf(`start the command with ./%s, or write "$MOLA_PROJECT/%[1]s"`, w.text)
			if w.place {
				verb = "may run"
			}
			if isDir(filepath.Join(p.Dir, w.text)) {
				advice = `name a script or .go files in "$MOLA_PROJECT" instead`
			}
			out = append(out, fmt.Sprintf("%s %s %s from the agent's workdir, where the agent can change it; %s", r.where, verb, w.text, advice))
		}
	}
	return out
}

// agentScripts finds words of a command that name a script of the project by a
// path relative to the workdir. It is a guess, good enough for a warning.
func (p *Project) agentScripts(run string) []word {
	words := p.follow(run)
	if path, _, _ := hookScript(run); path != "" {
		words = words[1:] // Mola runs the project's copy
	}
	var out []word
	for _, w := range words {
		if !relative(w.text) {
			continue
		}
		info, err := os.Stat(filepath.Join(p.Dir, w.text))
		if err != nil || !((w.runs || w.place) && (info.Mode().IsRegular() || info.IsDir()) || executable(info)) {
			continue
		}
		w = word{text: filepath.Clean(w.text), place: w.place}
		if !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}
