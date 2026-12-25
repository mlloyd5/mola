package main

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/plan"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// How a plan stands, as one word or two on the Plans screen.
const (
	planNew     = "not applied" // it has no tickets yet
	planErrors  = "has errors"  // its file doesn't pass check
	planChanged = "changed"     // its file, since it was applied
	planGone    = "file gone"
	planApplied = "applied"
	planDone    = "done" // every task is closed, and the epic isn't
	planClosed  = "closed"
)

// standing is how the plan stands. What keeps it from being applied comes
// first, as that is what the operator has to do.
func (pd *planned) standing() string {
	epic := pd.tickets.Epic
	switch {
	case epic != nil && epic.Status == ticketdb.StatusClosed:
		return planClosed
	case pd.invalid:
		return planErrors
	case epic == nil:
		return planNew
	case pd.file == nil:
		return planGone
	case pd.file.Hash != pd.tickets.Hash:
		return planChanged
	case !pd.open():
		return planDone
	}
	return planApplied
}

// taskStates are in the order that a plan's counts have: what needs the
// operator first.
var taskStates = []string{workCut, workFailed, workReview, "ready", workRunning, workQueued, "approved", workSpent, workUnrouted, workTriaging, workInProgress, "blocked", workWaiting, "closed"}

// counts says how many tasks are in each state: "1 ready · 2 blocked".
func (pd *planned) counts() string {
	n := map[string]int{}
	for _, key := range pd.order() {
		n[pd.state(key)]++
	}
	var out []string
	for _, st := range taskStates {
		if n[st] > 0 {
			out = append(out, fmt.Sprintf("%d %s", n[st], st))
		}
	}
	return strings.Join(out, " · ")
}

func (pd *planned) title() string {
	switch {
	case pd.tickets.Epic != nil:
		return pd.tickets.Epic.Title
	case pd.file != nil:
		return pd.file.Title
	}
	return ""
}

// plans lists every project's plans, each with its tasks under it.
func (s *snapshot) plans() {
	for _, p := range s.sites {
		eng, err := p.engine()
		w, read := siteWork{}, false
		if s.board != nil {
			w, read = s.board.sites[p]
		}
		head, detail := plural(len(w.plans), "plan"), p.dir
		switch {
		case err != nil:
			head, detail = "project does not load", err.Error()
		case !read:
			head = "reading plans…"
		case w.planErr != nil:
			head, detail = "could not read plans", eng.Store.Secrets.Redact(w.planErr.Error())
		case len(w.plans) == 0:
			head, detail = "no plans yet", "mola plan new <name> writes one in "+filepath.Join(p.dir, plan.Dir)
		}
		s.rows = append(s.rows, entry{eng: eng, key: p.dir, names: p.name, label: p.name + "   ·   " + head, detail: detail, members: []string{}})
		heading := len(s.rows) - 1
		// Closed plans are history: they go last, and have no tasks here.
		sorted := slices.Clone(w.plans)
		slices.SortStableFunc(sorted, func(a, b *planned) int {
			return boolInt(a.standing() == planClosed) - boolInt(b.standing() == planClosed)
		})
		width := 0
		for _, pd := range sorted {
			width = max(width, len(pd.name))
		}
		for _, pd := range sorted {
			members := s.plan(p, eng, pd, min(width, 30))
			s.rows[heading].members = append(s.rows[heading].members, members...)
		}
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// plan adds a plan and its tasks, and returns the keys of the tasks' rows.
func (s *snapshot) plan(p *site, eng *engine.Engine, pd *planned, width int) []string {
	scan := eng.Store.Secrets
	st := pd.standing()
	e := entry{eng: eng, key: p.dir + "\x00plan\x00" + pd.name, level: 1, word: st, title: pd.name, names: pd.name + " " + scan.Redact(pd.title()), state: st, members: []string{},
		label: fmt.Sprintf("  %-*s  %-11s  %s", width, pd.name, st, strings.Join(slices.DeleteFunc([]string{pd.counts(), scan.Redact(pd.title())}, func(s string) bool { return s == "" }), "   "))}
	e.narrow = fmt.Sprintf("  %s  %s  %s", pd.name, st, pd.counts())
	if pd.err != nil {
		e.narrow = ""
		e.label, e.detail = fmt.Sprintf("  %-*s  could not be read", width, pd.name), scan.Redact(pd.err.Error())
		s.rows = append(s.rows, e)
		return nil
	}
	e.detail = pd.advice()
	e.about = planText(pd, st, e.detail, scan.Redact)
	if d, cost, known, n := pd.spent(s.at); n > 0 {
		e.tail = spent(clock(d), cost, known)
		e.about = slices.Insert(e.about, 4, fmt.Sprintf("%s · %s · %s in all", plural(n, "run"), dollars(cost, known), clock(d)))
	}
	planActions(&e, p, eng, pd, st)
	s.rows = append(s.rows, e)
	heading := len(s.rows) - 1
	switch {
	case st == planClosed:
		return nil
	case pd.tickets.Epic == nil:
		s.drafted(p, eng, pd)
		return nil
	}
	width = 0
	for _, key := range pd.order() {
		width = min(24, max(width, len(key)))
	}
	for _, key := range pd.order() {
		s.rows[heading].members = append(s.rows[heading].members, s.task(p, eng, pd, key, width))
	}
	return s.rows[heading].members
}

// advice says what the operator can do about the plan next.
func (pd *planned) advice() string {
	path := plan.Rel(pd.name)
	switch pd.standing() {
	case planErrors:
		return path + " has errors: enter lists them, e opens it"
	case planNew:
		return "a shows the tickets that " + path + " would become"
	case planGone:
		if !pd.open() {
			return path + " is gone, and every task is closed: x closes the plan"
		}
		return path + " is gone; its tickets stay"
	case planChanged:
		return path + " changed since it was applied: a shows how"
	case planDone:
		return "Every task is closed: x closes the plan"
	case planClosed:
		return "Closed"
	}
	n := map[string]int{}
	for _, key := range pd.order() {
		n[pd.state(key)]++
	}
	var next []string
	if cut := n[workCut]; cut > 0 {
		next = append(next, fmt.Sprintf("%d interrupted below: r releases it, m marks its run failed", cut))
	}
	if ended := n[workReview] + n[workFailed]; ended == 1 {
		next = append(next, "1 waits for you below: enter reads it, then a or c accepts its work")
	} else if ended > 1 {
		next = append(next, fmt.Sprintf("%d wait for you below: enter reads one, then a or c accepts its work", ended))
	}
	if ready := len(pd.ready()); ready > 0 {
		next = append(next, fmt.Sprintf("%d can start: n shows what would run", ready))
	}
	return cmp.Or(strings.Join(next, " · "), "Nothing can start now; its tasks say what they wait for")
}

// open reports whether any of the plan's tasks isn't closed.
func (pd *planned) open() bool {
	return slices.ContainsFunc(pd.order(), func(k string) bool { return pd.state(k) != "closed" })
}

// spent sums up every run of the plan's tickets, also those that failed or came
// before the last.
func (pd *planned) spent(at time.Time) (d time.Duration, cost float64, known bool, n int) {
	known = true
	for _, m := range pd.tickets.Tasks {
		for _, r := range pd.runs[m.ID] {
			d, cost, known, n = d+took(&r, at), cost+r.CostUSD, known && r.CostKnown, n+1
		}
	}
	return d, cost, known, n
}

// ready are the tasks that can start.
func (pd *planned) ready() []routeRow {
	var out []routeRow
	for _, key := range pd.order() {
		if r, ok := pd.work[pd.tickets.Tasks[key].ID]; ok && r.startable() {
			out = append(out, r)
		}
	}
	return out
}

// planText is what enter reads on a plan: what is wrong with its file, then
// the file.
func planText(pd *planned, standing, advice string, clean func(string) string) []string {
	out := []string{pd.name, clean(pd.title()), "", standing + ": " + advice}
	if c := pd.counts(); c != "" {
		out = append(out, c)
	}
	if pd.tickets.Epic != nil {
		out = append(out, "epic "+pd.tickets.Epic.ID)
	}
	if len(pd.problems) > 0 {
		out = append(out, "")
		for _, p := range pd.problems {
			out = append(out, clean(problemLine(plan.Rel(pd.name), p)))
		}
	}
	if pd.file != nil {
		out = append(out, "", plan.Rel(pd.name))
		out = append(out, strings.Split(strings.TrimSpace(clean(pd.file.Text)), "\n")...)
	}
	return out
}

// planActions adds what can be done with a whole plan, and why the rest can't.
func planActions(e *entry, p *site, eng *engine.Engine, pd *planned, st string) {
	no := func(key, verb, why string) { e.cannot = append(e.cannot, noKey{key, verb, why}) }
	switch st {
	case planNew, planChanged:
		e.actions = append(e.actions, applyPlan(p, eng, pd.name))
	case planErrors:
		no("a", "apply", "its file has errors; enter lists them and e opens it")
	case planGone:
		no("a", "apply", "its file is gone")
	case planClosed:
		no("a", "apply", "the plan is closed")
	default:
		no("a", "apply", "its tickets are what the file says")
	}
	switch rows := pd.ready(); {
	case pd.tickets.Epic == nil:
		no("n", "start", "it has no tickets yet; apply it first")
	case len(rows) > 0 && st != planClosed:
		a := startPicks(picksOf(p, eng, rows), pd.left())
		a.about = "the " + countTickets(len(rows)) + " that can start, after showing what would run"
		if note := map[string]string{planChanged: "The file changed since it was applied", planErrors: "The file has errors now", planGone: "The file is gone"}[st]; note != "" {
			a.list = append([]string{"", note + "; this starts the tickets as they are."}, a.list...)
		}
		e.actions = append(e.actions, a)
	default:
		no("n", "start", "none of its tasks can start now")
	}
	if pd.file != nil || pd.invalid {
		e.actions = append(e.actions, editPlan(eng, pd.name), checkPlan(eng, pd.name))
	} else {
		no("e", "edit", "its file is gone")
	}
	switch {
	case pd.tickets.Epic == nil || st == planClosed:
	case pd.open():
		no("x", "close", "some of its tasks are open")
	case st == planChanged:
		no("x", "close", "its file changed since it was applied; apply it first")
	case st == planErrors:
		no("x", "close", "its file has errors; correct it and apply it first")
	default:
		e.actions = append(e.actions, closePlan(p, eng, pd.tickets.Epic.Common()))
	}
}

func picksOf(p *site, eng *engine.Engine, rows []routeRow) []pick {
	var out []pick
	for _, r := range rows {
		out = append(out, pickOf(p, eng, r))
	}
	return out
}

// left says why the open tasks that can't start don't.
func (pd *planned) left() []string {
	var out []string
	for _, key := range pd.order() {
		r, open := pd.work[pd.tickets.Tasks[key].ID]
		if !open || r.startable() {
			continue
		}
		why := pd.state(key)
		if b := pd.blocked[key]; b != "" {
			why = "waits for " + b
		}
		out = append(out, "not "+key+": "+why)
	}
	if len(out) > 0 {
		out = append([]string{""}, out...)
	}
	return out
}

// drafted lists the tasks of a plan that has no tickets yet.
func (s *snapshot) drafted(p *site, eng *engine.Engine, pd *planned) {
	if pd.file == nil {
		return
	}
	width := 0
	for _, t := range pd.file.Tasks {
		width = min(24, max(width, len(t.Key)))
	}
	for _, t := range pd.file.Tasks {
		note := "nothing to wait for"
		if len(t.After) > 0 {
			note = "after " + strings.Join(t.After, ", ")
		}
		text := []string{t.Title, "", "new: applying the plan makes it a ticket", note}
		if t.Check != "" {
			text = append(text, "check "+t.Check)
		}
		text = append(text, "", "Description", cmp.Or(t.Description, "(none)"), "", "Done when", cmp.Or(t.Acceptance, "(none)"))
		text = strings.Split(eng.Store.Secrets.Redact(strings.Join(text, "\n")), "\n")
		s.rows = append(s.rows, entry{eng: eng, key: p.dir + "\x00plan\x00" + pd.name + "\x00" + t.Key, level: 2, title: t.Key, about: text,
			label: fmt.Sprintf("    %-11s %s  %s  %s", "new", fit(t.Key, width), note, eng.Store.Secrets.Redact(t.Title)), detail: note,
			cannot: []noKey{{"n", "start", "it isn't a ticket yet; apply the plan first"}}})
	}
}

// task adds a plan's ticket and returns its key.
func (s *snapshot) task(p *site, eng *engine.Engine, pd *planned, key string, width int) string {
	m, st := pd.tickets.Tasks[key], pd.state(key)
	r, open := pd.work[m.ID]
	if st == workRunning {
		st = r.word()
	}
	var notes []string
	if b := pd.blocked[key]; b != "" && open {
		notes = append(notes, "waits for "+b)
	}
	if c := pd.checks[key]; c != "" && open {
		// A narrow row has room for how it ended or for its name, and the
		// text of the ticket has both.
		if name, result, ran := strings.Cut(c, " "); ran {
			c = result
		} else {
			c = name
		}
		notes = append(notes, "check "+c)
	}
	notes = append(notes, eng.Store.Secrets.Redact(m.Title))
	e := entry{eng: eng, key: p.dir + m.ID, level: 2, word: st,
		narrow: fmt.Sprintf("    %-11s %s %s  %s", st, fit(displayName(key), min(width, 12)), m.ID, strings.Join(notes, "  "))}
	if to := r.to(); to != "" {
		notes = slices.Insert(notes, 0, to)
	}
	e.label = fmt.Sprintf("    %-11s %s  %s  %s", st, fit(displayName(key), width), m.ID, strings.Join(notes, "  "))
	s.rows = append(s.rows, e)
	row := &s.rows[len(s.rows)-1]
	if !open {
		row.title, row.detail = m.ID, "Closed"
		row.about = append([]string{m.Title, "", "closed · " + m.ID, "", "Description"}, strings.Split(eng.Store.Secrets.Redact(m.Description), "\n")...)
		row.cannot = []noKey{{"n", "start", "it is closed"}}
		if last := pd.last(eng.Project, m.ID); last != nil {
			row.run, row.more, row.head = last.ID, runEvidence(eng, last.ID), 3
			row.tail = spent(clock(took(last, s.at)), last.CostUSD, last.CostKnown)
		}
		return row.key
	}
	row.detail = eng.Store.Secrets.Redact(r.reason())
	if b := pd.blocked[key]; b != "" {
		row.detail = "waits for " + b
	}
	if s.board != nil {
		row.tail = s.board.sites[p].spent(r, s.at)
	}
	s.ticket(row, p, eng, r)
	if c := pd.checks[key]; c != "" {
		row.text = slices.Insert(slices.Clone(row.text), 5, "check: "+c)
		row.head++
	}
	return row.key
}

// last is the latest run that worked on a ticket, not one that only judged it.
func (pd *planned) last(p *config.Project, id string) *store.Run {
	for _, r := range slices.Backward(pd.runs[id]) {
		if c := p.Tickets.Council; c == nil || r.Flow != c.Flow {
			return &r
		}
	}
	return nil
}

// applyPlan shows what applying the plan changes and, after a yes, does what
// mola plan apply does.
func applyPlan(p *site, eng *engine.Engine, name string) action {
	return action{key: "a", verb: "apply", kind: "apply", alone: true, tickets: true, does: "apply",
		about: "make its tasks tickets, after showing what changes",
		prepare: func(ctx context.Context, _ []item) (*prompt, error) {
			var buf strings.Builder
			o := operator{p: eng.Project, out: &buf, errOut: &buf, site: p.name}
			c, ps, err := plan.Diff(ctx, o.p, o.options(), o.worked, name)
			if err != nil {
				return nil, err
			}
			if c == nil {
				return nil, fmt.Errorf("%w; enter lists them", badPlan(plan.Rel(name), ps))
			}
			var list []string
			for _, w := range ps {
				list = append(list, problemLine(plan.Rel(name), w))
			}
			q := &prompt{ask: applyQuestion(c), list: append(list, c.Lines()...)}
			if c.Empty() {
				q.ask = "No ticket has to change. Record that " + plan.Rel(name) + " is applied as it is?"
			}
			q.carry = func(ctx context.Context) decision {
				created, changed := c.Counts()
				if _, err := c.Apply(ctx); err != nil {
					return decision{tickets: true, message: capitalize(err.Error())}
				}
				msg := fmt.Sprintf("Applied %s: %d created, %d changed", name, created, changed)
				if created > 0 {
					msg += ". n on the plan starts what is ready"
				}
				return decision{tickets: true, message: msg}
			}
			return q, nil
		}}
}

// closePlan closes the epic of a plan whose tasks are all closed.
func closePlan(p *site, eng *engine.Engine, epic ticket.Ticket) action {
	return action{key: "x", verb: "close", kind: "close", tickets: true, about: "the plan's epic, since every task is closed",
		ask: "Every task is closed. Close the plan's epic " + epic.ID + " too?", does: "close the plan in " + p.name,
		run: func(ctx context.Context) (string, error) {
			src, err := ticketdb.SourceFor(eng.Project)
			if err != nil {
				return "", err
			}
			defer src.Close()
			return "Closed " + epic.ID, ticket.Close(ctx, src, epic, "Closed from the Mola dashboard: every task of the plan is closed")
		}}
}

// edited is the end of an editor that was opened on a plan.
type edited struct {
	eng  *engine.Engine
	name string
	err  error
}

// editor opens a file the way git does: the setting can have arguments. Tests
// replace it.
var editor = func(path string) *exec.Cmd {
	return exec.Command("sh", "-c", cmp.Or(os.Getenv("VISUAL"), os.Getenv("EDITOR"), "vi")+` "$1"`, "sh", path)
}

func editPlan(eng *engine.Engine, name string) action {
	return action{key: "e", verb: "edit", kind: "edit", about: "open its file in $VISUAL, $EDITOR or vi, then check it",
		now: func() tea.Cmd {
			cmd := editor(filepath.Join(eng.Project.Dir, filepath.FromSlash(plan.Rel(name))))
			cmd.Dir = eng.Project.Dir
			return tea.ExecProcess(cmd, func(err error) tea.Msg { return edited{eng, name, err} })
		}}
}

// checkPlan reads the file again, whatever the clock says about it.
func checkPlan(eng *engine.Engine, name string) action {
	return action{key: "c", verb: "check", kind: "check", about: "read its file again and list what is wrong",
		now: func() tea.Cmd { return checked(eng, name) }}
}

// note is something to tell the operator after plans were read again.
type note string

// checked says what mola plan check would.
func checked(eng *engine.Engine, name string) tea.Cmd {
	return func() tea.Msg {
		path := plan.Rel(name)
		pl, ps, err := plan.Load(eng.Project, name)
		var msg string
		switch {
		case err != nil:
			msg = capitalize(err.Error())
		case plan.Failed(ps):
			i := slices.IndexFunc(ps, func(p plan.Problem) bool { return !p.Warning })
			msg = capitalize(badPlan(path, ps).Error()) + ". First: " + problemLine(path, ps[i])
		default:
			msg = path + " is a valid plan: " + plural(len(pl.Tasks), "task")
			if len(ps) > 0 {
				msg += ", " + plural(len(ps), "warning") + ". First: " + problemLine(path, ps[0])
			}
		}
		return note(eng.Store.Secrets.Redact(msg))
	}
}
