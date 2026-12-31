package plan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// Tickets are the ones a plan was applied to. The plan's label finds them, and
// only the operator's count: a run can put any label on what it files.
type Tickets struct {
	Epic  *ticketdb.Member // nil before the first apply
	Tasks map[string]ticketdb.Member
	// Order lists the keys of Tasks as they were created.
	Order []string
	// Hash is the file's when it was last applied.
	Hash string
}

// Applied reads what plan name was applied to. s may be nil, for a project
// with no tickets yet.
func Applied(ctx context.Context, s *ticketdb.Store, name string) (Tickets, error) {
	if s == nil {
		return Tickets{}, nil
	}
	all, err := s.Labelled(ctx, ticket.PlanLabel+name)
	if err != nil {
		return Tickets{}, err
	}
	ts, err := sortOut(name, all)
	if err == nil && ts.Epic != nil {
		ts.Hash, err = lastHash(ctx, s, ts.Epic.ID)
	}
	return ts, err
}

func sortOut(name string, all []ticketdb.Member) (Tickets, error) {
	ts := Tickets{Tasks: map[string]ticketdb.Member{}}
	for _, m := range all {
		key := m.Common().Label(ticket.TaskLabel)
		switch {
		case m.CreatedBy != ticketdb.Operator.String():
		case m.Type == ticket.TypeEpic:
			if ts.Epic != nil {
				return ts, fmt.Errorf("%s and %s are both epics with the label %s%s; remove it from the one that isn't the plan's", ts.Epic.ID, m.ID, ticket.PlanLabel, name)
			}
			ts.Epic = &m
		case key == "":
		default:
			if other, ok := ts.Tasks[key]; ok {
				return ts, fmt.Errorf("%s and %s both have the label %s%s; remove it from the one that isn't the plan's", other.ID, m.ID, ticket.TaskLabel, key)
			}
			ts.Tasks[key] = m
			ts.Order = append(ts.Order, key)
		}
	}
	if ts.Epic == nil && len(ts.Tasks) > 0 {
		return ts, fmt.Errorf("plan %s has tickets but no epic; if you took the label %s%s off its epic, put it back", name, ticket.PlanLabel, name)
	}
	return ts, nil
}

var hashNote = regexp.MustCompile(`^mola-plan: path=\S+ sha256=([0-9a-f]{64})$`)

func note(pl *Plan) string { return fmt.Sprintf("mola-plan: path=%s sha256=%s", pl.Path, pl.Hash) }

// lastHash reads the newest note that apply left on the epic.
func lastHash(ctx context.Context, s *ticketdb.Store, epic string) (string, error) {
	events, err := s.Events(ctx, epic)
	if err != nil {
		return "", err
	}
	for _, e := range slices.Backward(events) {
		var d struct{ Note string }
		if e.Actor != ticketdb.Operator.String() || json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		if m := hashNote.FindStringSubmatch(d.Note); m != nil {
			return m[1], nil
		}
	}
	return "", nil
}

// Worked returns those of the tickets ids that a run was started for. Not every
// flow claims its ticket, so the tickets alone don't say.
type Worked func(ctx context.Context, ids []string) ([]string, error)

// started reports whether a run has worked on m, or holds it. Such a ticket is
// never rewritten: the work was done for the text it has.
func (c *Change) started(m ticketdb.Member) bool {
	return m.Claimed || m.Assignee != "" || m.Status == ticketdb.StatusInProgress || slices.Contains(c.ran, m.ID)
}

// Change is what applying a plan's file would do to the project's tickets. It
// is bound to the file and the tickets it was made from: Apply refuses if any
// of them moved since.
type Change struct {
	Plan     *Plan
	Warnings []Problem

	p       *config.Project
	o       ticketdb.Options
	worked  Worked
	had     Tickets
	ran     []string       // tickets that worked returned
	epic    *ticketdb.Edit // changes to an epic that exists
	creates []Task         // each after the new ones it waits for
	updates []rewrite
	lines   []string
	alone   int // tickets that the owner's settings approve
}

// rewrite is what changes on the ticket of one task.
type rewrite struct {
	id          string
	edit        ticketdb.Edit
	on, off     []string // labels
	after       []string // task keys to wait for
	notAfter    []string // tickets not to wait for any more
	disapproved string   // the approval label, if it has it
}

// Diff compares plan name with the tickets it was applied to. With problems
// that aren't warnings it returns them and no change. It writes nothing.
func Diff(ctx context.Context, p *config.Project, o ticketdb.Options, worked Worked, name string) (*Change, []Problem, error) {
	// Tickets may still be in Beads, and applying would start a second store.
	if err := ticketdb.CheckMoved(p); err != nil {
		return nil, nil, err
	}
	pl, ps, err := Load(p, name)
	if err != nil || Failed(ps) {
		return nil, ps, err
	}
	s, err := ticketdb.OpenExisting(ticketdb.Path(p), o)
	if errors.Is(err, fs.ErrNotExist) {
		s, err = nil, nil
	}
	if err != nil {
		return nil, ps, err
	}
	if s != nil {
		defer s.Close()
	}
	c := &Change{Plan: pl, Warnings: ps, p: p, o: o, worked: worked}
	if c.had, err = Applied(ctx, s, name); err != nil {
		return nil, ps, err
	}
	if c.ran, err = worked(ctx, slices.Collect(maps.Keys(c.had.revisions()))); err != nil {
		return nil, ps, err
	}
	if err := c.compare(ctx, s); err != nil {
		return nil, ps, err
	}
	if e := c.had.Epic; e != nil && e.Status == ticketdb.StatusClosed && !c.Empty() {
		return nil, ps, fmt.Errorf("the plan's epic %s is closed; reopen it with mola ticket reopen %s, or give the new work its own plan", e.ID, e.ID)
	}
	return c, ps, nil
}

// Empty reports that no ticket would change. Apply then only records that the
// file as it is now has been applied, which needs no question.
func (c *Change) Empty() bool {
	return c.had.Epic != nil && c.epic == nil && len(c.creates)+len(c.updates) == 0
}

// Lines are what to show the operator before Apply, and safe to print.
func (c *Change) Lines() []string { return c.lines }

// Counts are how many tickets Apply creates and changes, the epic included.
func (c *Change) Counts() (created, changed int) {
	created, changed = len(c.creates), len(c.updates)
	if c.had.Epic == nil {
		created++
	} else if c.epic != nil {
		changed++
	}
	return created, changed
}

// Approves is how many of the plan's tickets the owner's settings approve once
// it is applied, those that wait for another one included.
func (c *Change) Approves() int { return c.alone }

// approved reports whether the owner's settings approve t once the plan is
// applied. m is its ticket, nil for a new one, and r what changes on that. An
// approval that a rewrite takes away can be one that they give again.
func (c *Change) approved(ctx context.Context, s *ticketdb.Store, t Task, m *ticketdb.Member, r rewrite) (bool, error) {
	at := t.route(c.Plan.Name)
	if m != nil { // the operator can have added labels
		at.Labels = append(slices.DeleteFunc(slices.Clone(m.Labels), func(l string) bool { return slices.Contains(r.off, l) }), r.on...)
	}
	fl := c.p.Flows[ticket.Decide(c.p, at, true).Flow]
	if !c.p.Approves(at.Type, at.Labels, true) || fl == nil || fl.Limits.MaxObjectiveRuns == 0 {
		return false, nil
	}
	if m == nil {
		return true, nil
	}
	if m.Status != ticketdb.StatusOpen || r.disapproved == "" && slices.Contains(m.Labels, c.p.Tickets.ApproveLabel) {
		return false, nil
	}
	held, err := s.HeldBack(ctx, m.ID)
	return !held, err
}

// compare fills in what has to change and the lines that say so.
func (c *Change) compare(ctx context.Context, s *ticketdb.Store) error {
	var made [][]string
	var more []string
	if e := c.had.Epic; e == nil {
		made = append(made, []string{"epic", c.Plan.Title})
	} else if edit, lines := edited(e.Ticket, c.Plan.Title, e.Type, e.Priority, c.Plan.Description, e.Acceptance); len(lines) > 0 {
		c.epic = &edit
		more = append(more, "~ epic ("+e.ID+")")
		more = append(more, lines...)
	}
	for _, t := range c.Plan.Tasks {
		m, ok := c.had.Tasks[t.Key]
		if !ok {
			if yes, err := c.approved(ctx, s, t, nil, rewrite{}); err != nil {
				return err
			} else if yes {
				c.alone++
			}
			made = append(made, c.described(t))
			continue
		}
		r, lines, err := c.rewrite(ctx, s, t, m)
		if err != nil {
			return err
		}
		if len(lines) == 0 || c.started(m) {
			r = rewrite{} // nothing is written, so an approval stays
		}
		again, err := c.approved(ctx, s, t, &m, r)
		if err != nil {
			return err
		}
		if again {
			c.alone++
		}
		head := t.Key + " (" + m.ID + ")"
		switch {
		case len(lines) == 0:
		case m.Status == ticketdb.StatusClosed:
			more = append(more, "= "+head+" is closed and stays as it is, though the file differs")
		case c.started(m):
			more = append(more, "= "+head+" has been started and stays as it is, though the file differs; put new work in a new task")
		default:
			switch {
			case r.disapproved != "" && again:
				head += ", which your settings approve again"
			case r.disapproved != "":
				head += ", which will need approving again"
			}
			c.updates = append(c.updates, r)
			more = append(more, "~ "+head)
			more = append(more, lines...)
		}
	}
	c.creates = ordered(c.Plan, c.had.Tasks)
	for _, key := range c.had.Order {
		if m := c.had.Tasks[key]; c.Plan.Task(key) == nil && m.Status != ticketdb.StatusClosed {
			more = append(more, fmt.Sprintf("= %s (%s) is no longer in the file and stays open; close it with mola ticket close %s if it isn't needed", key, m.ID, m.ID))
		}
	}
	c.lines = c.shown(append(columns(made), more...))
	return nil
}

// ordered lists the tasks with no ticket yet, each after those it waits for,
// and otherwise as in the file.
func ordered(pl *Plan, had map[string]ticketdb.Member) []Task {
	var out []Task
	done := map[string]bool{}
	var add func(t *Task)
	add = func(t *Task) {
		if _, ok := had[t.Key]; ok || done[t.Key] {
			return
		}
		done[t.Key] = true
		for _, k := range t.After {
			add(pl.Task(k))
		}
		out = append(out, *t)
	}
	for i := range pl.Tasks {
		add(&pl.Tasks[i])
	}
	return out
}

// described is a new task as the columns of one line.
func (c *Change) described(t Task) []string {
	to := "the council picks its flow"
	if d := ticket.Decide(c.p, t.route(c.Plan.Name), true); d.Flow != "" {
		to = "→ " + d.Flow
	}
	row := []string{t.Key, t.Title, fmt.Sprintf("%s P%d", t.kind(), t.priority()), to}
	var rest []string
	if len(t.After) > 0 {
		rest = append(rest, "after "+strings.Join(t.After, ", "))
	}
	if t.Check != "" {
		rest = append(rest, "check "+t.Check)
	}
	if len(t.Labels) > 0 {
		rest = append(rest, "labels "+strings.Join(t.Labels, ", "))
	}
	rest = append(rest, fmt.Sprintf("line %d", t.Line))
	return append(row, strings.Join(rest, " · "))
}

// columns lines up rows of new tickets.
func columns(rows [][]string) []string {
	var width []int
	for _, r := range rows {
		for i, cell := range r {
			if i == len(width) {
				width = append(width, 0)
			}
			// A long title moves only its own line.
			width[i] = max(width[i], min(utf8.RuneCountInString(cell), 48))
		}
	}
	var out []string
	for _, r := range rows {
		line := "+"
		for i, cell := range r {
			line += " " + cell + strings.Repeat(" ", max(0, width[i]-utf8.RuneCountInString(cell))+1)
		}
		out = append(out, strings.TrimRight(line, " "))
	}
	return out
}

// shown makes lines safe to print. The plan was checked, but a ticket's old
// text may hold anything.
func (c *Change) shown(lines []string) []string {
	scan := c.p.Secrets()
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = safe(scan.Redact(l))
	}
	return out
}

// description is the text for t's ticket: tickets have no field for files.
func (t Task) description() string {
	if len(t.Files) == 0 {
		return t.Description
	}
	return strings.TrimSpace(t.Description + "\n\nFiles: " + strings.Join(t.Files, ", "))
}

// labels are all those of t's ticket.
func (t Task) labels(plan string) []string {
	out := append(slices.Clone(t.Labels), ticket.PlanLabel+plan, ticket.TaskLabel+t.Key)
	if t.Check != "" {
		out = append(out, ticket.CheckLabel+t.Check)
	}
	return out
}

// rewrite compares t with its ticket m. The lines are empty when they agree.
func (c *Change) rewrite(ctx context.Context, s *ticketdb.Store, t Task, m ticketdb.Member) (rewrite, []string, error) {
	r := rewrite{id: m.ID}
	var lines []string
	r.edit, lines = edited(m.Ticket, t.Title, t.kind(), t.priority(), t.description(), t.Acceptance)

	want, now := t.labels(c.Plan.Name), m.Labels
	if c.started(m) || m.Status == ticketdb.StatusClosed {
		// mola advance moves its stage on from the one in the file.
		want = slices.DeleteFunc(want, isStage)
		now = slices.DeleteFunc(slices.Clone(now), isStage)
	}
	labels, waited, err := c.ours(ctx, s, m.ID)
	if err != nil {
		return r, nil, err
	}
	if t.firstStage && slices.ContainsFunc(now, func(l string) bool { return isStage(l) && !labels[l] }) {
		want = slices.DeleteFunc(want, isStage) // the operator chose another
	}
	for _, l := range want {
		if !slices.Contains(now, l) {
			r.on, lines = append(r.on, l), append(lines, "    + label "+l)
		}
	}
	// What the operator added by hand stays.
	staged := slices.ContainsFunc(want, isStage)
	for _, l := range now {
		if slices.Contains(want, l) || l == c.p.Tickets.ApproveLabel || !labels[l] && !(staged && isStage(l)) {
			continue
		}
		r.off, lines = append(r.off, l), append(lines, "    - label "+l)
	}

	waits := map[string]bool{} // keys it waits for now
	for _, key := range c.had.Order {
		o := c.had.Tasks[key]
		if !slices.Contains(m.Links, ticketdb.Link{Kind: ticketdb.WaitsFor, Other: o.ID}) {
			continue
		}
		if waits[key] = true; !slices.Contains(t.After, key) && waited[o.ID] {
			r.notAfter, lines = append(r.notAfter, o.ID), append(lines, "    - after "+key)
		}
	}
	for _, k := range t.After {
		if !waits[k] {
			r.after, lines = append(r.after, k), append(lines, "    + after "+k)
		}
	}
	if l := c.p.Tickets.ApproveLabel; slices.Contains(m.Labels, l) {
		r.disapproved = l
	}
	return r, lines, nil
}

// ours finds the labels, and the tickets waited for, that ticket id has from an
// apply. The operator added the others by hand.
func (c *Change) ours(ctx context.Context, s *ticketdb.Store, id string) (labels, waits map[string]bool, err error) {
	events, err := s.Events(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	labels, waits = map[string]bool{}, map[string]bool{}
	for _, e := range events {
		var d struct {
			Labels             []string
			Links              []ticketdb.Link
			Label, Kind, Other string
			Plan               string
		}
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		// An event says that the ticket didn't have it before, so the last one
		// decides.
		switch mine := d.Plan == c.Plan.Name; e.Kind {
		case "create":
			for _, l := range d.Labels {
				labels[l] = true
			}
			for _, l := range d.Links {
				if l.Kind == ticketdb.WaitsFor {
					waits[l.Other] = true
				}
			}
		case "label":
			labels[d.Label] = mine
		case "link":
			if d.Kind == ticketdb.WaitsFor {
				waits[d.Other] = mine
			}
		}
	}
	return labels, waits, nil
}

func isStage(label string) bool { return strings.HasPrefix(label, config.StageLabel) }

// edited is the edit that gives t these fields, and lines that show it.
func edited(t ticketdb.Ticket, title, typ string, priority int, description, acceptance string) (e ticketdb.Edit, lines []string) {
	if title != t.Title {
		e.Title, lines = &title, append(lines, "    title: "+t.Title+" → "+title)
	}
	if typ != t.Type {
		e.Type, lines = &typ, append(lines, "    type: "+t.Type+" → "+typ)
	}
	if priority != t.Priority {
		e.Priority, lines = &priority, append(lines, fmt.Sprintf("    priority: %d → %d", t.Priority, priority))
	}
	if description != t.Description {
		e.Description, lines = &description, append(append(lines, "    description:"), changedLines(t.Description, description)...)
	}
	if acceptance != t.Acceptance {
		e.Acceptance, lines = &acceptance, append(append(lines, "    done when:"), changedLines(t.Acceptance, acceptance)...)
	}
	return e, lines
}

// changedLines lists the lines that left old and those that came in new.
func changedLines(old, new string) []string {
	split := func(s string) []string {
		if s == "" {
			return nil
		}
		return strings.Split(s, "\n")
	}
	a, b := split(old), split(new)
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		a, b = a[1:], b[1:]
	}
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	var out []string
	add := func(sign, l string) { out = append(out, strings.TrimRight("      "+sign+" "+l, " ")) }
	// The table takes len(a)*len(b); past this, show the whole block replaced.
	if len(a)*len(b) > 1<<20 {
		for _, l := range a {
			add("-", l)
		}
		for _, l := range b {
			add("+", l)
		}
		return out
	}
	// same[i][j] is how many lines a[i:] and b[j:] have in common, in order.
	same := make([][]int, len(a)+1)
	for i := range same {
		same[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				same[i][j] = same[i+1][j+1] + 1
			} else {
				same[i][j] = max(same[i+1][j], same[i][j+1])
			}
		}
	}
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			i, j = i+1, j+1
		case j == len(b) || i < len(a) && same[i+1][j] >= same[i][j+1]:
			add("-", a[i])
			i++
		default:
			add("+", b[j])
			j++
		}
	}
	return out
}

// Stale refuses an Apply whose diff no longer describes what it would do. It
// is a ticket.ErrChanged, so the command exits 13.
type Stale struct{ What string }

func (e *Stale) Error() string {
	return e.What + " changed since the difference was shown; nothing was written, so look at it again"
}

func (e *Stale) Is(target error) bool { return target == ticket.ErrChanged }

// Apply makes the change in one transaction, as the operator, and returns the
// ID of the epic. New and changed tickets are left unapproved.
func (c *Change) Apply(ctx context.Context) (epic string, err error) {
	b, err := read(filepath.Join(c.p.Dir, Dir, c.Plan.Name+".md"))
	if errors.Is(err, os.ErrNotExist) || err == nil && hash(b) != c.Plan.Hash {
		return "", &Stale{c.Plan.Path}
	}
	if err != nil {
		return "", err
	}
	if c.Empty() && c.had.Hash == c.Plan.Hash {
		return c.had.Epic.ID, nil
	}
	s, err := ticketdb.Open(ticketdb.Path(c.p), c.o)
	if err != nil {
		return "", err
	}
	defer s.Close()
	err = s.Batch(ctx, ticketdb.Operator, map[string]any{"plan": c.Plan.Name}, func(b *ticketdb.Batch) error {
		if err := c.unmoved(ctx, b); err != nil {
			return err
		}
		epic, err = c.write(ctx, b)
		return err
	})
	return epic, err
}

// unmoved checks that the plan's tickets are the ones the diff was made from,
// at the same revisions, and that no run was started for one it rewrites.
func (c *Change) unmoved(ctx context.Context, b *ticketdb.Batch) error {
	all, err := b.Labelled(ctx, ticket.PlanLabel+c.Plan.Name)
	if err != nil {
		return err
	}
	now, err := sortOut(c.Plan.Name, all)
	if err != nil {
		return err
	}
	if !maps.Equal(now.revisions(), c.had.revisions()) {
		return &Stale{"a ticket of plan " + c.Plan.Name}
	}
	// A run that claims nothing leaves the revision as it was.
	var ids []string
	for _, r := range c.updates {
		ids = append(ids, r.id)
	}
	if ran, err := c.worked(ctx, ids); err != nil {
		return err
	} else if len(ran) > 0 {
		return &Stale{"a ticket of plan " + c.Plan.Name}
	}
	return nil
}

func (ts Tickets) revisions() map[string]int64 {
	out := map[string]int64{}
	if ts.Epic != nil {
		out[ts.Epic.ID] = ts.Epic.Revision
	}
	for _, m := range ts.Tasks {
		out[m.ID] = m.Revision
	}
	return out
}

func (c *Change) write(ctx context.Context, b *ticketdb.Batch) (string, error) {
	epic, err := c.writeEpic(ctx, b)
	if err != nil {
		return "", err
	}
	ids := map[string]string{}
	for key, m := range c.had.Tasks {
		ids[key] = m.ID
	}
	for _, t := range c.creates {
		n := ticketdb.New{Title: t.Title, Description: t.description(), Acceptance: t.Acceptance,
			Type: t.Type, Priority: t.Priority, Labels: t.labels(c.Plan.Name),
			Links: []ticketdb.Link{{Kind: ticketdb.Parent, Other: epic}}}
		for _, k := range t.After {
			n.Links = append(n.Links, ticketdb.Link{Kind: ticketdb.WaitsFor, Other: ids[k]})
		}
		made, err := b.Create(ctx, n)
		if err != nil {
			return "", fmt.Errorf("task %s: %w", t.Key, err)
		}
		ids[t.Key] = made.ID
	}
	// Every old link goes before any new one: two tasks that swap their order
	// would otherwise wait for each other for a moment, which is refused.
	for _, r := range c.updates {
		for _, other := range r.notAfter {
			b.Unlink(ctx, r.id, ticketdb.WaitsFor, other)
		}
	}
	for _, r := range c.updates {
		if err := r.write(ctx, b, ids); err != nil {
			return "", fmt.Errorf("%s: %w", r.id, err)
		}
	}
	if c.had.Hash != c.Plan.Hash {
		err = b.Note(ctx, epic, note(c.Plan))
	}
	return epic, err
}

func (c *Change) writeEpic(ctx context.Context, b *ticketdb.Batch) (string, error) {
	if e := c.had.Epic; e != nil {
		if c.epic != nil {
			return e.ID, b.Edit(ctx, e.ID, *c.epic)
		}
		return e.ID, nil
	}
	made, err := b.Create(ctx, ticketdb.New{Title: c.Plan.Title, Description: c.Plan.Description,
		Type: ticket.TypeEpic, Labels: []string{ticket.PlanLabel + c.Plan.Name}})
	return made.ID, err
}

// write makes r's changes. The batch keeps the first error for the last call
// to return.
func (r rewrite) write(ctx context.Context, b *ticketdb.Batch, ids map[string]string) error {
	err := b.Edit(ctx, r.id, r.edit)
	for _, l := range r.off {
		err = b.RemoveLabel(ctx, r.id, l)
	}
	for _, l := range r.on {
		err = b.AddLabel(ctx, r.id, l)
	}
	for _, k := range r.after {
		err = b.Link(ctx, r.id, ticketdb.WaitsFor, ids[k])
	}
	if r.disapproved != "" {
		err = b.RemoveLabel(ctx, r.id, r.disapproved)
	}
	return err
}
