package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// mark is a row chosen with space: its name, and the version of it that was
// on screen, so a decision never reaches a row that has changed since.
type mark struct{ name, version string }

// item is one row that a decision will act on.
type item struct {
	action
	mark
	key    string // the row's
	title  string // the ticket's
	ticket string // as entry.ticket
}

// prompt is a question waiting for the operator, about one row or several.
type prompt struct {
	ask   string
	input string // label of the text the question takes, if any
	text  string
	note  string   // how the text will be read, or why it is refused
	bad   bool     // the text is refused
	list  []string // what will be done, read to the end before y works
	items []item
	marks bool // the items were marked, not just selected
	// A prompt with now needs no answer, and one with prepare must read what
	// it asks about first.
	now     func() tea.Cmd
	prepare func(context.Context) (*prompt, error)
	// carry does what the operator agreed to for all the items together,
	// instead of each item's own function.
	carry func(context.Context) decision
}

// asked is a prompt that has been prepared, or why there is none.
type asked struct {
	id  int
	p   *prompt
	err error
}

// prepare reads what p asks about, away from the screen.
func (m *dashboard) prepare(p *prompt) tea.Cmd {
	m.asking++
	m.waiting, m.message = true, "Reading what "+p.items[0].verb+" would do…"
	id, ctx := m.asking, m.ctx
	return func() tea.Msg {
		q, err := p.prepare(ctx)
		return asked{id, q, err}
	}
}

// stopWaiting drops a question that is still being prepared.
func (m *dashboard) stopWaiting() {
	if m.waiting {
		m.asking++
		m.waiting, m.message = false, ""
	}
}

// answered opens a prepared question, unless the operator went on.
func (m *dashboard) answered(v asked) {
	if !m.waiting || v.id != m.asking {
		return
	}
	m.waiting, m.message = false, ""
	if v.err != nil {
		m.message = m.eng.Store.Secrets.Redact(v.err.Error())
		return
	}
	m.confirm = v.p
	m.showList()
}

// decision is what came of carrying out a prompt.
type decision struct {
	message string
	tickets bool
	tab     int
	eng     *engine.Engine
	failed  map[string]mark // rows it didn't work on, to mark again
	done    []string        // tickets that it changed as the operator saw them
}

// name identifies the row in a question about several rows.
func (r entry) name() string {
	switch {
	case r.title != "":
		return r.title
	case r.candidate != nil:
		return r.candidate.Attempt
	case r.run != "":
		return r.run
	}
	return r.key
}

// version changes whenever the row stops being what the operator marked: a
// ticket's text, state or flow, or the run behind any row.
func (r entry) version() string { return r.rev + "\x00" + r.state + "\x00" + r.run }

func (r entry) mark() mark { return mark{r.name(), r.version()} }

// markable rows can be chosen together for one decision.
// Space on a heading marks what is under it instead.
func (r entry) markable() bool { return r.members == nil && (len(r.actions) > 0 || r.text != nil) }

// offer is what key would do to the row.
func (r entry) offer(key string) (item, bool) {
	i := slices.IndexFunc(r.actions, func(a action) bool { return a.key == key })
	if i < 0 {
		return item{}, false
	}
	it := item{action: r.actions[i], mark: r.mark(), key: r.key, ticket: r.ticket}
	if r.text != nil {
		it.title = r.text[0]
	}
	return it, true
}

func (m dashboard) isMarked(r entry) bool {
	k, ok := m.marked[r.key]
	return ok && k.version == r.version()
}

// markedRows are the chosen rows, in screen order.
func (m dashboard) markedRows() []entry {
	var out []entry
	for _, r := range m.screen.rows {
		if m.isMarked(r) {
			out = append(out, r)
		}
	}
	return out
}

func (m dashboard) markCount() int { return len(m.markedRows()) }

// hidden is how many marked rows the filter keeps off the screen. Keys act on
// them too.
func (m dashboard) hidden() int {
	n := m.markCount()
	for _, r := range m.rows() {
		if m.isMarked(r) {
			n--
		}
	}
	return n
}

// toggle marks a row, or those shown under a heading, or clears them.
func (m *dashboard) toggle(r entry) {
	rows := []entry{r}
	if !r.markable() {
		rows = nil
		for _, x := range m.rows() {
			if x.markable() && slices.Contains(r.members, x.key) {
				rows = append(rows, x)
			}
		}
	}
	m.setMarks(rows)
}

// toggleAll marks every row that offers a decision, or clears every mark.
func (m *dashboard) toggleAll() {
	var rows []entry
	for _, r := range m.rows() {
		if len(r.actions) > 0 && r.markable() {
			rows = append(rows, r)
		}
	}
	if m.allMarked(rows) {
		m.unmark()
	} else {
		m.setMarks(rows)
	}
}

// unmark clears every mark, and with them what was said about marks.
func (m *dashboard) unmark() { m.marked, m.dropped, m.lost = nil, nil, false }

func (m dashboard) allMarked(rows []entry) bool {
	return !slices.ContainsFunc(rows, func(r entry) bool { return !m.isMarked(r) })
}

// setMarks marks rows, unless they all are already, when it clears them.
func (m *dashboard) setMarks(rows []entry) {
	all := m.allMarked(rows)
	m.lost = false
	if m.marked == nil {
		m.marked = map[string]mark{}
	}
	for _, r := range rows {
		if all {
			delete(m.marked, r.key)
		} else {
			m.marked[r.key] = r.mark()
			m.forget(r.name())
		}
	}
	if len(m.marked) == 0 {
		m.unmark()
	}
}

// forget leaves name out of the notice about dropped marks.
func (m *dashboard) forget(name string) {
	m.dropped = slices.DeleteFunc(slices.Clone(m.dropped), func(n string) bool { return n == name })
}

// unmarkChanged drops the marks of rows that are gone or have changed since
// they were marked, and remembers them for the notice. Marks can last for
// minutes and cover rows that are off screen, so the operator wouldn't see
// the change.
func (m *dashboard) unmarkChanged() {
	if m.run != "" || m.screen.err != nil || len(m.marked) == 0 {
		return
	}
	same := map[string]bool{}
	for _, r := range m.screen.rows {
		same[r.key] = m.isMarked(r)
	}
	var names []string
	for key, k := range m.marked {
		if !same[key] {
			delete(m.marked, key)
			names = append(names, k.name)
			m.forget(k.name)
		}
	}
	if len(names) == 0 {
		return
	}
	slices.Sort(names)
	m.dropped = append(names, m.dropped...) // the latest first, as the rest may only be counted
	m.lost = len(m.marked) == 0
}

// notice says which marks were dropped. It stands before the message, which
// may be the result of a decision, because a long line loses its end. A short
// screen has one line for both, and there the result comes first: it is shown
// nowhere else.
func (m dashboard) notice() string {
	if len(m.dropped) == 0 {
		return m.message
	}
	out := "Changed, so unmarked: " + some(m.dropped)
	if m.lost {
		out += ". Nothing is marked now; move or press esc before deciding"
	}
	switch {
	case m.message == "":
		return out
	case m.height < shortScreen:
		return m.message + " · " + out
	}
	return out + " · " + m.message
}

// some lists up to four names and counts the rest.
func some(names []string) string {
	list := strings.Join(names[:min(4, len(names))], ", ")
	if len(names) > 4 {
		list += fmt.Sprintf(" and %d more", len(names)-4)
	}
	return list
}

// ask builds the question for key about the marked rows that offer it, or
// about the selected row when none is marked. It returns nil if key isn't a
// decision here, with the reason if it could have been one.
func (m dashboard) ask(key string, selected entry) (*prompt, string) {
	if m.lost {
		// The key was meant for the marks that a refresh has just dropped,
		// not for the row under the cursor. The notice says what to do.
		return nil, ""
	}
	marked := m.markedRows()
	rows := marked
	if len(marked) == 0 {
		rows = []entry{selected}
	}
	var items []item
	unjudged := 0 // rows that have no flow to approve until the council's verdict
	for _, r := range rows {
		it, ok := r.offer(key)
		if !ok {
			if strings.HasPrefix(r.state, workTriaging+" ") {
				unjudged++
			}
			continue
		}
		if it.judges && m.changed(r.ticket, r.rev) {
			return nil, r.name() + " changed since you read it; press enter to read it again"
		}
		// A plan's row has no text of its own, but the tickets it starts do.
		for _, p := range it.starts {
			if key := ticketKey(p.site, p.id); p.approves && key != r.ticket && m.changed(key, p.rev) {
				return nil, p.id + " changed since you read it; press enter on its own row to read it again"
			}
		}
		items = append(items, it)
	}
	if len(items) > 0 {
		return together(items, len(rows)-len(items), unjudged, len(marked) > 0)
	}
	for _, r := range m.screen.rows {
		if it, ok := r.offer(key); ok && len(marked) > 0 {
			return nil, fmt.Sprintf("None of the %d marked can %s%s", len(marked), it.verb, waitForCouncil(it.verb, unjudged))
		}
	}
	if len(marked) == 0 {
		if why := selected.why(key); why != "" {
			return nil, capitalize(why)
		}
	}
	return nil, ""
}

// together makes one question of items, unless they need different ones.
func together(items []item, skipped, unjudged int, marked bool) (*prompt, string) {
	first := items[0]
	for _, it := range items {
		if it.kind != first.kind {
			return nil, fmt.Sprintf("%s means %s on some marked rows and %s on others; mark one kind at a time", it.key, first.verb, it.verb)
		}
	}
	if first.now != nil || first.alone {
		if len(items) > 1 {
			return nil, capitalize(first.verb) + " works on one row at a time"
		}
	}
	if first.now != nil {
		return &prompt{items: items, now: first.now}, ""
	}
	if first.prepare == nil {
		return question(items, skipped, unjudged, marked), ""
	}
	p := &prompt{items: items}
	p.prepare = func(ctx context.Context) (*prompt, error) {
		q, err := first.prepare(ctx, items)
		if err == nil {
			q.items, q.marks = items, marked
			q.ask += leftAlone(first.verb, skipped, unjudged)
		}
		return q, err
	}
	return p, ""
}

// waitForCouncil says that n of the rows can't be approved because the
// council comes first. Other decisions don't need its verdict.
func waitForCouncil(verb string, n int) string {
	switch {
	case n == 0 || verb != "approve":
		return ""
	case n == 1:
		return "; 1 waits for the council"
	}
	return fmt.Sprintf("; %d wait for the council", n)
}

// typed sets the text and checks it for every item, so that nothing starts
// or is written when one of them would refuse it.
func (p *prompt) typed(text string) {
	p.text, p.note, p.bad = text, "", false
	for _, it := range p.items {
		if it.check == nil {
			continue
		}
		note, err := it.check(text)
		if err != nil {
			p.note, p.bad = err.Error(), true
			return
		}
		p.note = cmp.Or(p.note, note)
	}
}

// question asks once about every item. Marked ones are listed, one line each
// with what happens to it, because the question has no room to say it. That
// goes for a single one too: the cursor has usually moved on to another row,
// and a delivery's number is the same in two projects.
//
// skipped is how many other marked rows it leaves alone, unjudged of them
// because the council comes first.
func question(items []item, skipped, unjudged int, marked bool) *prompt {
	p := &prompt{items: items, marks: marked}
	stopped, workers := false, map[string]bool{}
	var also []string
	manual := map[string]bool{} // flows that get the typed inputs
	failed := 0
	for _, it := range items {
		if it.failed {
			failed++
		}
		stopped = stopped || it.stopped
		if it.worker != "" {
			workers[it.worker] = true
			if it.input != "" {
				manual[it.worker] = true
			}
		}
		if it.also != "" && !slices.Contains(also, it.also) {
			also = append(also, it.also)
		}
		if p.input == "" {
			p.input = it.input
		}
	}
	if len(items) == 1 {
		p.ask, p.list = items[0].ask, items[0].list
		if marked {
			p.list = listed(items)
		}
		if stopped {
			p.ask = "Worker stopped and effects checked? " + p.ask
		}
	} else {
		p.ask, p.list = counts(items, func(i item) string { return i.verb }, "%[2]s %[1]d", " and "), listed(items)
		p.ask = capitalize(p.ask) + " marked, as listed above?"
		if stopped {
			p.ask = "Workers stopped and effects checked? " + p.ask
		}
		switch n := len(workers); {
		case n == 1:
			p.ask += " Starts 1 worker, which keeps going if you quit."
		case n > 1:
			p.ask += fmt.Sprintf(" Starts %d workers, one per flow, that keep going if you quit.", n)
		}
		if failed > 0 {
			p.ask += fmt.Sprintf(" %d of the %d runs FAILED.", failed, len(items))
		}
		if len(manual) > 1 {
			also = append(also, "The same inputs go to every manual flow.")
		}
		for _, s := range also {
			p.ask += " " + s
		}
	}
	p.ask += leftAlone(items[0].verb, skipped, unjudged)
	if p.input != "" {
		p.typed("")
	}
	return p
}

// leftAlone says how many marked rows a decision doesn't reach.
func leftAlone(verb string, skipped, unjudged int) string {
	why := waitForCouncil(verb, unjudged)
	switch skipped {
	case 0:
		return ""
	case 1:
		return " 1 other marked can't and is left alone" + why + "."
	}
	return fmt.Sprintf(" %d other marked can't and are left alone%s.", skipped, why)
}

// listed is one line for each item, under a count of where they will run.
func listed(items []item) []string {
	var out []string
	if to := counts(items, func(i item) string { return i.to }, "%d to %s", ", "); to != "" && len(items) > 1 {
		out = append(out, to, "")
	}
	for _, it := range items {
		out = append(out, it.line())
		if it.list != nil {
			out = append(append(out, it.list...), "")
		}
	}
	return out
}

// line is what will happen to the item, in a list of several.
func (i item) line() string {
	line := i.name + "  " + i.does
	if i.title != "" {
		line += "  ·  " + i.title
	}
	return line
}

// counts groups items by what of returns, in the order first met. format
// takes the count and the group.
func counts(items []item, of func(item) string, format, sep string) string {
	n := map[string]int{}
	var groups []string
	for _, it := range items {
		g := of(it)
		if g == "" {
			continue
		}
		if n[g] == 0 {
			groups = append(groups, g)
		}
		n[g]++
	}
	for i, g := range groups {
		groups[i] = fmt.Sprintf(format, n[g], g)
	}
	return strings.Join(groups, sep)
}

func plural(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// showList opens the list a question is about as text.
func (m *dashboard) showList() {
	if m.confirm.list != nil {
		m.title, m.offset, m.open = m.confirm.items[0].verb, 0, nil
		m.text = m.wrap(m.confirm.list, m.width)
	}
}

// close puts the question away, with its list.
func (m *dashboard) close() {
	if m.confirm.list != nil {
		m.text = nil
	}
	m.confirm = nil
}

// carryOut does what the operator agreed to and reports how it went. Every
// mark is cleared, even with one item: the next key must not reach rows left
// over from this decision.
func (m *dashboard) carryOut(p prompt) tea.Cmd {
	m.unmark()
	m.busy = true
	m.message = "Working: " + p.items[0].verb
	if len(p.items) > 1 {
		m.message += fmt.Sprintf(" (%d)", len(p.items))
	}
	ctx, tab, eng := m.ctx, m.tab, m.eng
	return func() tea.Msg {
		var d decision
		switch {
		case p.carry != nil:
			d = p.carry(ctx)
		case p.items[0].start != nil:
			d = p.start() // only n starts workers, and it does nothing else
		default:
			d = p.do(ctx)
		}
		d.tab, d.eng = tab, eng
		if !p.marks {
			d.failed = nil // a mark that the operator didn't make would take the next key
		}
		return d
	}
}

// decided shows what came of a decision and marks the rows it failed on
// again, unless another list has been opened meanwhile.
func (m *dashboard) decided(d decision) {
	m.busy, m.leaving, m.message = false, false, d.message
	for _, t := range d.done {
		delete(m.seen, t) // the change since they read it is their own
	}
	if len(d.failed) == 0 || d.tab != m.tab || !m.home() && d.eng != m.eng {
		return
	}
	m.lost = false
	if m.marked == nil {
		m.marked = map[string]mark{}
	}
	for key, k := range d.failed {
		if _, ok := m.marked[key]; !ok {
			m.marked[key] = k
		}
	}
}

type failure struct {
	item
	err error
}

// do carries out each item in turn. A parent ticket can't close before its
// children, which are often listed after it, so those refused for that are
// tried again for as long as something else got done.
func (p prompt) do(ctx context.Context) decision {
	var done, changed []string
	var failed []failure
	for left := p.items; len(left) > 0; {
		var parents []failure
		before := len(done)
		for _, it := range left {
			msg, err := it.do(ctx, p.text)
			var open *ticketdb.OpenChildrenError
			switch {
			case err == nil:
				done, changed = append(done, msg), append(changed, it.ticket)
			case errors.As(err, &open):
				parents = append(parents, failure{it, err})
			default:
				failed = append(failed, failure{it, err})
			}
		}
		left = nil
		if len(done) == before {
			failed = append(failed, parents...)
			break
		}
		for _, f := range parents {
			left = append(left, f.item)
		}
	}
	d := p.report(done, failed)
	d.done = changed
	return d
}

// report gives one result as it is, and several as counts with the first
// failure, which is usually the one to act on.
func (p prompt) report(done []string, failed []failure) decision {
	d := decision{failed: map[string]mark{}}
	for _, it := range p.items {
		d.tickets = d.tickets || it.tickets
	}
	for _, f := range failed {
		d.failed[f.key] = f.mark
	}
	verb := capitalize(p.items[0].verb)
	switch {
	case len(done)+len(failed) == 1 && len(failed) == 1:
		d.message = failed[0].err.Error()
	case len(done)+len(failed) == 1:
		d.message = done[0]
	case len(failed) == 0:
		d.message = fmt.Sprintf("%s: %d done", verb, len(done))
	default:
		first := failed[0].err.Error()
		if !strings.Contains(first, failed[0].name) {
			first = failed[0].name + ": " + first
		}
		// The hints show what is still marked, which can change after this.
		d.message = fmt.Sprintf("%s: %d done, %d failed. First: %s", verb, len(done), len(failed), first)
	}
	return d
}

// offered lists the keys that any of rows offers, each once with everything
// it can mean.
func offered(rows []entry) (keys []noKey) {
	for _, r := range rows {
		for _, a := range r.actions {
			i := slices.IndexFunc(keys, func(k noKey) bool { return k.key == a.key })
			if i < 0 {
				keys = append(keys, noKey{key: a.key, verb: a.verb})
			} else if !slices.Contains(strings.Split(keys[i].verb, "/"), a.verb) {
				keys[i].verb += "/" + a.verb
			}
		}
	}
	return keys
}

// markKeys are the hints while rows are marked, hidden of them by the filter.
func markKeys(rows []entry, hidden int) string {
	out := fmt.Sprintf(" %d marked", len(rows))
	if hidden > 0 {
		out += fmt.Sprintf(" (%d hidden)", hidden)
	}
	out += ": "
	for _, k := range offered(rows) {
		out += k.key + " " + k.verb + "  "
	}
	return out
}
