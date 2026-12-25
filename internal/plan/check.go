package plan

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// Dir holds a project's plans.
const Dir = "plans"

// Rel is where plan name is kept, relative to the project.
func Rel(name string) string { return Dir + "/" + name + ".md" }

// ValidName refuses a name that can't be both a file name and a label.
func ValidName(name string) error {
	if !config.PlanWord.MatchString(name) {
		return errors.New("a plan's name is up to 50 lowercase letters, digits and dashes, such as csv-export")
	}
	return nil
}

// Names lists the plans with a file in p, sorted.
func Names(p *config.Project) ([]string, error) {
	files, err := os.ReadDir(filepath.Join(p.Dir, Dir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var out []string
	for _, f := range files {
		if name, ok := strings.CutSuffix(f.Name(), ".md"); ok && ValidName(name) == nil {
			out = append(out, name)
		}
	}
	return out, err
}

// Load reads and checks plan name of p.
func Load(p *config.Project, name string) (*Plan, []Problem, error) {
	if err := ValidName(name); err != nil {
		return nil, nil, err
	}
	b, err := read(filepath.Join(p.Dir, Dir, name+".md"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, fmt.Errorf("there is no %s in %s; write one with mola plan new %s", Rel(name), p.Dir, name)
	}
	if err != nil {
		return nil, nil, err
	}
	pl, ps := Check(p, name, b)
	return pl, ps, nil
}

// LoadFile is Load for a file that isn't one of the project's plans yet, such
// as an agent's draft.
func LoadFile(p *config.Project, path string) (*Plan, []Problem, error) {
	b, err := read(path)
	if err != nil {
		return nil, nil, err
	}
	pl, ps := Check(p, "", b)
	return pl, ps, nil
}

// read returns a file's bytes, up to just over what Parse accepts.
func read(path string) ([]byte, error) {
	// Opening a pipe would wait for a writer.
	if fi, err := os.Stat(path); err != nil {
		return nil, err
	} else if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s isn't a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxBytes+1))
}

// Check parses the text of plan name, "" for a draft without one, and checks it
// against p: what Parse finds, likely secrets,
// and what would keep a task from becoming a ticket that can run. The plan is
// nil if its text must not be shown.
func Check(p *config.Project, name string, text []byte) (*Plan, []Problem) {
	var ps []Problem
	if len(text) <= maxBytes {
		for _, f := range p.Secrets().Find(string(text)) {
			ps = append(ps, Problem{Line: f.Line, Text: "a likely secret (" + f.Kind + "); say where the value is kept instead"})
		}
	}
	if len(ps) > 0 {
		return nil, ps
	}
	pl, ps := Parse(text)
	if pl == nil { // its problems quote nothing
		return nil, ps
	}
	pl.Name, pl.Path, pl.Text, pl.Hash = name, Rel(name), string(text), hash(text)
	c := &checker{p: p, pl: pl, ps: ps}
	c.stage()
	c.tasks()
	c.after()
	if !Failed(c.ps) {
		c.overlaps()
	}
	if pl.Questions > 0 {
		c.warn(pl.Questions, "open questions are left; an agent will guess the answers")
	}
	for i := range c.ps {
		c.ps[i].Text = safe(c.ps[i].Text)
	}
	slices.SortStableFunc(c.ps, func(a, b Problem) int { return a.Line - b.Line })
	return pl, c.ps
}

func hash(text []byte) string { return fmt.Sprintf("%x", sha256.Sum256(text)) }

type checker struct {
	p  *config.Project
	pl *Plan
	ps []Problem
}

func (c *checker) errorf(line int, format string, args ...any) {
	c.ps = append(c.ps, Problem{Line: line, Text: fmt.Sprintf(format, args...)})
}

func (c *checker) warn(line int, format string, args ...any) {
	c.ps = append(c.ps, Problem{Line: line, Text: fmt.Sprintf(format, args...), Warning: true})
}

// stage puts each task that names no stage in the first one. Without a stage,
// the first mola advance would send its ticket there after the work was done.
func (c *checker) stage() {
	stages := c.p.Tickets.Stages
	if len(stages) == 0 {
		return
	}
	for i := range c.pl.Tasks {
		if t := &c.pl.Tasks[i]; !slices.ContainsFunc(t.Labels, isStage) {
			t.Labels, t.firstStage = append(t.Labels, config.StageLabel+stages[0]), true
		}
	}
}

func (c *checker) tasks() {
	if len(c.p.Routes) == 0 {
		c.errorf(0, "mola.yaml has no routes, so no flow would run these tasks")
	}
	seen := map[string]int{}
	for _, t := range c.pl.Tasks {
		if first := seen[t.Key]; first > 0 {
			c.errorf(t.Line, "task %s is already on line %d; give one of them another key", t.Key, first)
		} else {
			seen[t.Key] = t.Line
		}
		if t.Title == templateTask {
			c.errorf(t.Line, "this is still the template's task; write your own")
		}
		ok := c.fields(t)
		if !ok || len(c.p.Routes) == 0 {
			continue
		}
		d := ticket.Decide(c.p, t.route(c.pl.Name), true)
		if d.State == ticket.Unrouted {
			c.errorf(t.Line, "no route in mola.yaml matches %s (type %s, priority %d%s)", t.Key, t.kind(), t.priority(), labelText(t.Labels))
		}
		if fl := c.p.Flows[d.Flow]; fl != nil && t.Check != "" && !c.p.ReadsCheck(fl, t.Check) {
			c.warn(t.Line, "flow %s doesn't run check %s; give the step that does the work this hook: after: [{name: acceptance, check: \"{{ .Event.check }}\"}]", d.Flow, t.Check)
		}
	}
}

func labelText(labels []string) string {
	if len(labels) == 0 {
		return ", no labels"
	}
	return ", labels " + strings.Join(labels, " ")
}

func (t Task) kind() string {
	if t.Type == "" {
		return "task"
	}
	return t.Type
}

func (t Task) priority() int {
	if t.Priority == nil {
		return ticketdb.DefaultPriority
	}
	return *t.Priority
}

// route is the ticket t would become, as far as routes can tell.
func (t Task) route(plan string) ticket.Ticket {
	return ticket.Ticket{Title: t.Title, Description: t.Description, Acceptance: t.Acceptance,
		Type: t.kind(), Priority: t.priority(), Labels: t.labels(plan), Status: ticketdb.StatusOpen}
}

// fields checks a task's settings, and reports whether a route could be found
// from them.
func (c *checker) fields(t Task) bool {
	before := len(c.ps)
	switch {
	case t.Type == ticket.TypeEpic:
		c.errorf(t.Line, "a task can't be an epic, which never runs; the plan itself becomes one")
	case !slices.Contains(ticketdb.Types, t.kind()):
		c.errorf(t.Line, "unknown type %q (want bug, feature, task or chore)", t.Type)
	}
	if n := t.priority(); n < 0 || n > 4 {
		c.errorf(t.Line, "priority %d is outside 0 (first) to 4", n)
	}
	stages := 0
	for _, l := range t.Labels {
		if l == c.p.Tickets.ApproveLabel {
			c.errorf(t.Line, "a plan can't approve its own tasks; remove the label %s", l)
		}
		for _, own := range []string{ticket.PlanLabel, ticket.TaskLabel, ticket.CheckLabel} {
			if strings.HasPrefix(l, own) {
				c.errorf(t.Line, "labels that start with %s are set by mola plan apply; remove %s", own, l)
			}
		}
		if s, ok := strings.CutPrefix(l, config.StageLabel); ok && len(c.p.Tickets.Stages) > 0 {
			if stages++; stages > 1 {
				c.errorf(t.Line, "a task has one stage label at most")
			}
			if !slices.Contains(c.p.Tickets.Stages, s) {
				c.errorf(t.Line, "stage %s isn't in tickets.stages (%s)", s, strings.Join(c.p.Tickets.Stages, ", "))
			}
		}
	}
	ok := len(c.ps) == before
	switch _, known := c.p.Checks[t.Check]; {
	case t.Check == "" || known:
	case !config.PlanWord.MatchString(t.Check):
		c.errorf(t.Line, "check is the name of a check, in lowercase letters, digits and dashes, not a command")
	case len(c.p.Checks) == 0:
		c.errorf(t.Line, "unknown check %q; name its command under checks in mola.yaml", t.Check)
	default:
		c.errorf(t.Line, "unknown check %q (mola.yaml has %s)", t.Check, strings.Join(slices.Sorted(maps.Keys(c.p.Checks)), ", "))
	}
	return ok
}

// after checks the order of the tasks: every key exists and none waits for
// itself.
func (c *checker) after() {
	for _, t := range c.pl.Tasks {
		for _, k := range t.After {
			if c.pl.Task(k) == nil {
				c.errorf(t.Line, "%s comes after %q, which isn't a task in this plan", t.Key, k)
			}
		}
	}
	const visiting, done = 1, 2
	state := map[string]int{}
	var on []string // the tasks being visited
	var visit func(t *Task)
	visit = func(t *Task) {
		switch state[t.Key] {
		case visiting:
			loop := append(on[slices.Index(on, t.Key):], t.Key)
			c.errorf(t.Line, "these tasks wait for each other, so none can start: %s", strings.Join(loop, " → "))
			return
		case done:
			return
		}
		state[t.Key], on = visiting, append(on, t.Key)
		for _, k := range t.After {
			if next := c.pl.Task(k); next != nil {
				visit(next)
			}
		}
		state[t.Key], on = done, on[:len(on)-1]
	}
	for i := range c.pl.Tasks {
		visit(&c.pl.Tasks[i])
	}
}

// Task returns the task with key, or nil.
func (pl *Plan) Task(key string) *Task {
	for i := range pl.Tasks {
		if pl.Tasks[i].Key == key {
			return &pl.Tasks[i]
		}
	}
	return nil
}

// overlaps warns about tasks that may change the same files while neither
// waits for the other.
func (c *checker) overlaps() {
	waits := map[string]map[string]bool{}
	var all func(key string) map[string]bool
	all = func(key string) map[string]bool {
		if waits[key] == nil {
			waits[key] = map[string]bool{}
			for _, k := range c.pl.Task(key).After {
				waits[key][k] = true
				for far := range all(k) {
					waits[key][far] = true
				}
			}
		}
		return waits[key]
	}
	m := &matcher{left: maxMatching}
	for i, b := range c.pl.Tasks {
		for _, a := range c.pl.Tasks[:i] {
			if m.left < 0 {
				c.warn(0, "there are too many files patterns to compare them all; other tasks may change the same files")
				return
			}
			if all(a.Key)[b.Key] || all(b.Key)[a.Key] {
				continue
			}
			if x, y, ok := m.shared(a.Files, b.Files); ok {
				both := x
				if x != y {
					both += " and " + y
				}
				c.warn(b.Line, "%s and %s may change the same files (%s) and neither comes after the other", a.Key, b.Key, both)
			}
		}
	}
}

// maxMatching is far more than real plans need, and a fraction of a second.
const maxMatching = 10e6

// matcher compares files patterns. left is how many more steps it may take: a
// plan can hold enough wildcards to keep it busy for minutes.
type matcher struct{ left int }

// shared returns the first pattern of each list that can name the same file.
func (m *matcher) shared(a, b []string) (x, y string, ok bool) {
	for _, x := range a {
		for _, y := range b {
			if m.overlap(x, y) {
				return x, y, true
			}
		}
	}
	return "", "", false
}

// overlap reports whether some path matches both patterns. ** is any number of
// directories, and *, ? and [...] match within one name. A pattern for a
// directory also covers what is in it.
func (m *matcher) overlap(a, b string) bool {
	split := func(p string) []string { return append(strings.Split(path.Clean(p), "/"), "**") }
	return meet(m, split(a), split(b), func(s string) bool { return s == "**" }, func(a, b string) bool {
		if !strings.ContainsAny(a+b, "*?[") {
			return a == b
		}
		return meet(m, runes(a), runes(b), func(r rune) bool { return r == '*' }, func(a, b rune) bool {
			return a == b || a == '?' || b == '?'
		})
	})
}

// runes reads a character class as any one character, which can only find an
// overlap too many.
func runes(name string) []rune {
	var out []rune
	r := []rune(name)
	for i := 0; i < len(r); i++ {
		if end := slices.Index(r[i:], ']'); r[i] == '[' && end > 0 {
			out, i = append(out, '?'), i+end
			continue
		}
		out = append(out, r[i])
	}
	return out
}

// meet reports whether two patterns can match the same sequence. star is true
// for an element that stands for any number of others, and same for two
// elements that can match the same one.
func meet[T any](m *matcher, a, b []T, star func(T) bool, same func(a, b T) bool) bool {
	m.left -= (len(a) + 1) * (len(b) + 1)
	// next[j] is the answer for the rest of a after element i, and b[j:].
	next := make([]bool, len(b)+1)
	for i := len(a); i >= 0; i-- {
		row := make([]bool, len(b)+1)
		for j := len(b); j >= 0; j-- {
			switch {
			case i == len(a) && j == len(b):
				row[j] = true
			case i < len(a) && star(a[i]):
				row[j] = next[j] || j < len(b) && row[j+1]
			case j < len(b) && star(b[j]):
				row[j] = row[j+1] || i < len(a) && next[j]
			default:
				row[j] = i < len(a) && j < len(b) && next[j+1] && same(a[i], b[j])
			}
		}
		next = row
	}
	return next[0]
}
