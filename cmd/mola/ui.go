package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/workspace"
)

var screens = []string{"Attention", "Work", "Live", "Flows", "Runs", "Inbox", "Experiments", "Pools"}

// Attention and Work cover every project; the rest show one at a time.
const (
	tabAttention = iota
	tabWork
	tabLive
	tabFlows
	tabRuns
	tabInbox
	tabExperiments
	tabPools
)

type entry struct {
	run                string
	key, label, detail string
	candidate          *store.Candidate
	eng                *engine.Engine // the row's project, if not the dashboard's
	tab                int            // screen that enter opens, if not 0
	title              string
	text               []string // a ticket to read
	actions            []action
	// ticket names the row's ticket, the same on every screen, and rev is
	// the version of it that text and actions were made from.
	ticket, rev string
	members     []string // rows that space marks along with this one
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

// markable rows can be chosen together for one decision.
func (r entry) markable() bool { return len(r.actions) > 0 || r.text != nil }

// prompt is a question waiting for the operator, about one row or several.
type prompt struct {
	ask     string
	input   string // label of the text the question takes, if any
	text    string
	list    []string // what y acts on, read to the end before y works
	actions []action
}

type snapshot struct {
	run   string
	tab   int
	rows  []entry
	at    time.Time
	err   error
	eng   *engine.Engine
	sites []*site
	board *board
}
type refresh struct{ at time.Time }
type decision struct {
	message string
	tickets bool
}
type dashboard struct {
	run                     string
	ctx                     context.Context
	eng                     *engine.Engine
	sites                   []*site
	board                   *board
	reads                   int // readings of tickets under way
	screen                  snapshot
	tab, pos, width, height int
	selected, back          string // row keys: current, and to return to
	loading, busy           bool
	message                 string
	confirm                 *prompt
	marked                  map[string]bool // row keys chosen with space
	title                   string
	text                    []string // a patch or ticket, shown instead of rows
	offset                  int
	seen                    map[string]string // entry.ticket to the rev whose text was opened
}

func cmdUI(ctx context.Context, e *engine.Engine, temp bool, args []string) error {
	if len(args) != 0 {
		return fmt.Errorf("usage: mola ui")
	}
	sites, err := openSites(e, temp)
	if err != nil {
		return err
	}
	defer func() {
		for _, s := range sites {
			if eng, _ := s.engine(); eng != e {
				s.close()
			}
		}
	}()
	m := dashboard{ctx: ctx, eng: e, sites: sites, width: 90, height: 24, loading: true, reads: 1}
	_, err = tea.NewProgram(m, tea.WithContext(ctx), tea.WithoutSignalHandler()).Run()
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func (m dashboard) Init() tea.Cmd { return tea.Batch(m.read(), m.readBoard()) }

func (m dashboard) read() tea.Cmd {
	return func() tea.Msg {
		s := snapshot{tab: m.tab, at: time.Now(), run: m.run, eng: m.eng, sites: m.sites, board: m.board}
		s.err = s.read(m.ctx, m.eng)
		return s
	}
}
func (m dashboard) readBoard() tea.Cmd {
	return func() tea.Msg { return loadBoard(m.ctx, m.sites) }
}

// project names the project that the single-project screens show.
func (m dashboard) project() string {
	for _, s := range m.sites {
		if eng, _ := s.engine(); eng == m.eng {
			return s.name
		}
	}
	return ""
}

// follow moves to the database of the project on screen once its first run
// has created one; until then it was shown from an empty in-memory store.
// Every screen checks on each refresh; the ticket board also reopens it.
func (m *dashboard) follow() bool {
	for _, s := range m.sites {
		if eng, _ := s.engine(); eng == m.eng {
			s.handoff()
		}
	}
	for _, s := range m.sites {
		if eng, err := s.engine(); err == nil && eng != nil && eng != m.eng && sameDir(s.dir, m.eng.Project.Dir) {
			m.eng = eng
			return true
		}
	}
	return false
}

// nextProject skips projects that don't load.
func (m *dashboard) nextProject() bool {
	at := -1
	var engines []*engine.Engine
	for _, s := range m.sites {
		if eng, err := s.engine(); eng != nil && err == nil {
			if eng == m.eng {
				at = len(engines)
			}
			engines = append(engines, eng)
		}
	}
	if len(engines) == 0 || len(engines) == 1 && at == 0 {
		return false
	}
	m.eng = engines[(at+1)%len(engines)]
	return true
}
func tickUI(at time.Time) tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return refresh{at} })
}
func (m *dashboard) load() tea.Cmd {
	if m.loading {
		return nil
	}
	m.loading = true
	return m.read()
}

// show replaces the rows with a fresh view of the current tab and run.
func (m *dashboard) show() tea.Cmd {
	m.pos, m.selected = 0, ""
	m.screen = snapshot{tab: m.tab, run: m.run}
	return m.load()
}

// loadTickets reads tickets again unless a reading is under way.
func (m *dashboard) loadTickets() tea.Cmd {
	if m.reads > 0 {
		return nil
	}
	return m.startReading()
}

// startReading reads tickets whatever else is under way; readings merge.
func (m *dashboard) startReading() tea.Cmd {
	m.reads++
	return m.readBoard()
}

// changed reports whether the operator read r's ticket and it has changed
// since. The row follows every refresh, so the ticket's own guard compares
// with what is on the row now, not with what they read.
func (m dashboard) changed(r entry) bool {
	rev, ok := m.seen[r.ticket]
	return ok && r.ticket != "" && rev != r.rev
}

// opened remembers which version of r's ticket the operator read.
func (m *dashboard) opened(r entry) {
	if r.ticket == "" {
		return
	}
	if m.seen == nil {
		m.seen = map[string]string{}
	}
	m.seen[r.ticket] = r.rev
}

// wrap fits lines to the screen for the text view.
func (m dashboard) wrap(lines []string) []string {
	return strings.Split(ansi.Wrap(displayLines(lines), max(20, m.width-2), ""), "\n")
}

// page is how many rows or lines of text fit on screen, over a blank line.
// What stands below them varies: a long question takes lines from the list
// it is about, so it has to be counted before y can trust textEnd.
func (m dashboard) page() int { return max(1, m.height-5-len(m.below())) }

// textFits reports whether the screen has room for any of the text.
func (m dashboard) textFits() bool { return m.height-4-len(m.below()) > 0 }

// textEnd reports whether the last line of the text is on screen.
func (m dashboard) textEnd() bool { return m.textFits() && m.offset+m.page() >= len(m.text) }

// below is what stands between the rows and the key hints: the selected
// row's detail and the message, or a question, which is never cut off.
func (m dashboard) below() []string {
	if m.confirm != nil {
		return m.question()
	}
	detail := ""
	if m.text == nil && m.screen.err == nil && len(m.screen.rows) > 0 {
		detail = displayName(m.screen.rows[m.pos].detail)
	}
	out := []string{muted.Render(" " + detail)}
	msg := m.wrapped(m.eng.Store.Secrets.Redact(m.message))
	most := 3
	if m.height < 12 {
		most = 1
	}
	if len(msg) > most {
		msg = append(msg[:most-1:most-1], strings.Join(msg[most-1:], " "))
	}
	for _, line := range msg {
		out = append(out, accent.Render(" "+line))
	}
	return out
}

// question is the open question and the text typed into it, at least two
// lines so that a short one doesn't move the rows.
func (m dashboard) question() []string {
	var out []string
	for _, line := range m.wrapped(m.confirm.ask) {
		out = append(out, accent.Render(" "+line))
	}
	if m.confirm.input != "" {
		field := m.confirm.input + ": " + displayName(m.confirm.text) + "█"
		// Keep the end of a long entry, where the cursor is, in view.
		if w := max(10, m.width-2); ansi.StringWidth(field) > w {
			field = ansi.TruncateLeft(field, ansi.StringWidth(field)-w+1, "…")
		}
		out = append(out, " "+field)
	}
	if len(out) == 1 {
		out = append([]string{""}, out...)
	}
	return out
}

func (m dashboard) wrapped(s string) []string {
	return strings.Split(ansi.Wrap(displayName(s), max(20, m.width-2), ""), "\n")
}

// answers are the key hints under a question.
func (m dashboard) answers() string {
	yes, cancel := "y yes", "any other key cancels"
	if m.confirm.input != "" {
		yes, cancel = "enter go ahead", "esc cancel   ctrl+u clear"
	}
	switch {
	case m.confirm.list == nil:
		return " " + yes + "   " + cancel
	case !m.textFits():
		return " esc cancel   too few lines to show the list"
	case !m.textEnd():
		return " ↓ read the rest, then " + yes[:strings.Index(yes, " ")] + "   esc cancel"
	}
	return " ↑↓ scroll   " + yes + "   esc cancel"
}

// scroll moves the text view for an arrow key and reports whether it was one.
func (m *dashboard) scroll(key string) bool {
	switch key {
	case "j", "down":
		m.offset = min(len(m.text)-1, m.offset+1)
	case "k", "up":
		m.offset = max(0, m.offset-1)
	default:
		return false
	}
	return true
}

func (m *dashboard) selectRow(pos int) {
	m.pos = max(0, min(len(m.screen.rows)-1, pos))
	if len(m.screen.rows) > 0 {
		m.selected = m.screen.rows[m.pos].key
	}
}
func (m dashboard) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = max(1, v.Width), max(1, v.Height)
		if m.confirm != nil && m.confirm.list != nil {
			m.showList() // wrapped for the old width, its lines could be cut off
		}
	case refresh:
		if v.at == m.screen.at {
			m.follow()
			cmd = m.load()
		}
		// Tickets are a local query, so each tick reads them again; that also
		// retries projects that didn't load.
		if m.tab <= tabWork && m.run == "" && m.board != nil {
			cmd = tea.Batch(cmd, m.loadTickets())
		}
	case *board:
		m.reads = max(0, m.reads-1)
		m.board = m.board.merge(v)
		if m.follow() {
			cmd = m.load()
		}
	case snapshot:
		m.loading = false
		if v.tab != m.tab || v.run != m.run || v.eng != m.eng {
			cmd = m.load()
			break
		}
		m.screen = v
		for i, r := range v.rows {
			if r.key == m.selected {
				m.pos = i
				break
			}
		}
		m.selectRow(m.pos)
		cmd = tickUI(v.at)
	case decision:
		m.busy = false
		m.message = v.message
		if v.tickets {
			// Read now: a reading under way may predate the change.
			cmd = m.startReading()
		}
	case tea.PasteMsg:
		if m.confirm != nil && m.confirm.input != "" {
			p := *m.confirm
			p.text += strings.Join(strings.Fields(v.Content), " ")
			m.confirm = &p
		}
	case tea.KeyPressMsg:
		key := v.String()
		typing := m.confirm != nil && m.confirm.input != ""
		if key == "ctrl+c" || key == "q" && !typing {
			return m, tea.Quit
		}
		if typing {
			p := *m.confirm
			m.confirm = &p
			switch key {
			case "enter":
				if p.list != nil && !m.textEnd() {
					break // as with y below
				}
				m.close()
				cmd = m.carryOut(p)
			case "esc":
				m.close()
			case "up", "down":
				if p.list != nil {
					m.scroll(key)
				}
			case "backspace":
				if r := []rune(p.text); len(r) > 0 {
					p.text = string(r[:len(r)-1])
				}
			case "ctrl+u":
				p.text = ""
			default:
				if v.Text != "" {
					p.text += v.Text
				}
			}
			break
		}
		if m.confirm != nil {
			p := *m.confirm
			if p.list != nil && (m.scroll(key) || key == "y" && !m.textEnd()) {
				break // y waits until every listed line has been on screen
			}
			m.close()
			if key == "y" {
				cmd = m.carryOut(p)
			}
			break
		}
		if m.text != nil {
			if !m.scroll(key) && (key == "esc" || key == "d" || key == "enter") {
				m.text = nil
			}
			break
		}
		var row entry
		if len(m.screen.rows) != 0 {
			row = m.screen.rows[m.pos]
		}
		if !m.busy && m.run == "" && m.markCount() > 0 && key != "space" && key != "*" {
			if p, why := m.ask(key); p != nil {
				m.confirm = p
				m.showList()
				break
			} else if why != "" {
				m.message = why
				break
			}
		} else if !m.busy {
			if i := slices.IndexFunc(row.actions, func(a action) bool { return a.key == key }); i >= 0 {
				a := row.actions[i]
				if a.judges && m.changed(row) {
					m.message = row.title + " changed since you read it; press enter to read it again"
					break
				}
				m.confirm = &prompt{ask: a.ask, input: a.input, list: a.list, actions: []action{a}}
				m.showList()
				break
			}
		}
		switch key {
		case "space":
			if m.run == "" {
				m.toggle(row)
				m.selectRow(m.pos + 1)
			}
		case "*":
			if m.run == "" {
				m.toggleAll()
			}
		case "tab", "right", "left", "shift+tab", "1", "2", "3", "4", "5", "6", "7", "8":
			switch key {
			case "left", "shift+tab":
				m.tab = (m.tab + len(screens) - 1) % len(screens)
			case "tab", "right":
				m.tab = (m.tab + 1) % len(screens)
			default:
				m.tab = int(key[0] - '1')
			}
			m.run, m.marked = "", nil
			if !m.busy {
				m.message = ""
			}
			cmd = m.show()
		case "o":
			if m.tab > tabWork && m.nextProject() {
				m.run, m.marked = "", nil
				cmd = m.show()
			}
		case "g":
			if m.tab <= tabWork && m.run == "" {
				cmd = m.loadTickets()
			}
		case "j", "down":
			m.selectRow(m.pos + 1)
		case "k", "up":
			m.selectRow(m.pos - 1)
		case "enter", "t":
			switch {
			case key == "enter" && row.text != nil:
				m.title, m.offset = row.title, 0
				m.text = m.wrap(row.text)
				m.opened(row)
				if !m.busy {
					m.message = ""
				}
			case key == "enter" && row.tab != 0:
				m.tab = row.tab
				cmd = m.show()
			case row.run != "":
				if row.eng != nil {
					m.eng = row.eng
				}
				m.run, m.back = row.run, row.key
				cmd = m.show()
			}
		case "esc":
			if m.run == "" && m.markCount() > 0 {
				m.marked = nil
				break
			}
			if m.run != "" {
				m.run = ""
				cmd = m.show()
				m.selected = m.back
			}
			if !m.busy {
				m.message = ""
			}
		case "d":
			c := row.candidate
			if c == nil || c.Patch == "" || m.busy {
				break
			}
			data, err := workspace.ReadPatch(c.Patch, c.PatchSHA256)
			if err != nil {
				m.message = err.Error()
				break
			}
			m.title = "verified patch"
			m.text = strings.Split(expandTabs(string(data)), "\n")
			m.offset = 0
		}
	}
	return m, cmd
}

var accent = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#67E8C4"))
var muted = lipgloss.NewStyle().Foreground(lipgloss.Color("#929BB2"))
var highlight = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F0F4FF")).Background(lipgloss.Color("#30395E"))

func (m dashboard) View() tea.View {
	var lines []string
	add := func(s string) { lines = append(lines, ansi.Truncate(s, m.width, "…")) }
	add(accent.Render(" MOLA ") + muted.Render(" / mission control    "+m.screen.at.Local().Format(time.TimeOnly)))
	tabs := ""
	for i, title := range screens {
		label := fmt.Sprintf(" %d %s ", i+1, title)
		if i == m.tab {
			tabs += highlight.Render(label)
		} else {
			tabs += muted.Render(label)
		}
	}
	if m.width < ansi.StringWidth(tabs) {
		tabs = accent.Render(fmt.Sprintf(" %d / %s", m.tab+1, screens[m.tab]))
	}
	add(tabs)
	where := ""
	if name := m.project(); name != "" && (m.tab > tabWork || m.run != "") {
		where = " " + displayName(name)
	} else if m.tab <= tabWork && m.run == "" {
		where = " all projects · tickets "
		if m.board == nil {
			where += "reading…"
		} else {
			where += "read " + m.board.oldest().Local().Format(time.TimeOnly)
		}
	}
	if m.run != "" {
		where += "  " + displayName(m.run)
	}
	add(muted.Render(where))
	page := m.page()
	footer := " ↑↓ select   ←→ tabs   q quit"
	if m.run != "" {
		footer += "   esc back"
	} else if m.tab == tabLive || m.tab == tabRuns {
		footer += "   enter timeline"
	}
	if m.tab > tabWork && len(m.sites) > 1 {
		footer += "   o next project"
	}
	switch {
	case m.text != nil:
		for _, line := range m.text[m.offset:min(len(m.text), m.offset+page)] {
			add(" " + displayName(line))
		}
		footer = " ↑↓ scroll   esc close " + m.title + "   q quit"
	case m.screen.err != nil:
		add(" " + displayName(m.eng.Store.Secrets.Redact(m.screen.err.Error())))
	case len(m.screen.rows) == 0:
		if m.screen.at.IsZero() {
			add(" Reading local state…")
		} else if m.tab == tabAttention && m.run == "" && m.board == nil {
			add(" Nothing local needs you. Reading tickets…")
		} else if m.tab == tabAttention && m.run == "" {
			add(" Nothing needs you.")
		} else {
			add(" No entries.")
		}
	default:
		marks := m.markedRows()
		start := max(0, min(m.pos-page/2, len(m.screen.rows)-page))
		for i := start; i < min(len(m.screen.rows), start+page); i++ {
			row := m.screen.rows[i]
			label := displayName(row.label)
			if len(marks) > 0 {
				// A column for marks appears only while something is marked.
				if m.marked[row.key] {
					label = "● " + label
				} else {
					label = "  " + label
				}
			}
			if i == m.pos {
				add(highlight.Render(" › " + label + " "))
				if len(marks) > 0 {
					footer = markKeys(marks) + " esc unmark  " + footer
				} else {
					footer = rowKeys(row, m.run == "" && m.tab <= tabWork) + footer
				}
			} else {
				add("   " + label)
			}
		}
		if len(marks) == 0 && m.run == "" && slices.ContainsFunc(m.screen.rows, func(r entry) bool { return r.markable() }) {
			footer += "   space mark"
		}
	}
	bottom := m.below()
	if m.confirm != nil {
		footer = m.answers()
	}
	bottom = append(bottom, muted.Render(footer))
	if m.confirm == nil {
		// A tiny screen keeps the row that keys act on and loses the hints.
		bottom = bottom[:max(0, min(len(bottom), m.height-4))]
	}
	rows := max(0, m.height-len(bottom))
	lines = lines[:min(len(lines), rows)]
	for len(lines) < rows {
		add("")
	}
	for _, line := range bottom {
		add(line)
	}
	v := tea.NewView(strings.Join(lines[:min(len(lines), m.height)], "\n"))
	v.AltScreen = true
	return v
}

// rowKeys puts what the selected row offers ahead of the general keys, which
// matter less on a narrow terminal.
func rowKeys(r entry, home bool) string {
	var keys string
	for _, a := range r.actions {
		keys += " " + a.key + " " + a.verb + "  "
	}
	if c := r.candidate; c != nil && c.Patch != "" {
		keys += " d patch  "
	}
	if !home {
		return keys
	}
	switch {
	case r.text != nil && r.run != "":
		keys += " enter read   t timeline  "
	case r.text != nil:
		keys += " enter read  "
	case r.tab != 0:
		keys += " enter open  "
	case r.run != "":
		keys += " enter timeline  "
	}
	return keys
}

// markKeys lists the decisions any marked row offers, each once.
func markKeys(rows []entry) string {
	keys := fmt.Sprintf(" %d marked: ", len(rows))
	seen := map[string]bool{}
	for _, r := range rows {
		for _, a := range r.actions {
			if !seen[a.key] {
				seen[a.key] = true
				keys += a.key + " " + a.verb + "  "
			}
		}
	}
	return keys
}

// expandTabs keeps indentation that displayName would turn into question marks.
func expandTabs(s string) string { return strings.ReplaceAll(s, "\t", "    ") }

// displayLines makes each line safe while keeping the breaks between them.
func displayLines(lines []string) string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = displayName(expandTabs(l))
	}
	return strings.Join(out, "\n")
}

// markedRows are the chosen rows still on screen, in screen order.
func (m dashboard) markedRows() []entry {
	var out []entry
	for _, r := range m.screen.rows {
		if m.marked[r.key] {
			out = append(out, r)
		}
	}
	return out
}

func (m dashboard) markCount() int { return len(m.markedRows()) }

// toggle marks a row, or a project heading's rows, or clears them.
func (m *dashboard) toggle(r entry) {
	keys := r.members
	if r.markable() {
		keys = []string{r.key}
	}
	m.setMarks(keys)
}

// toggleAll marks every row that can be marked, or clears them all.
func (m *dashboard) toggleAll() {
	var keys []string
	for _, r := range m.screen.rows {
		if r.markable() {
			keys = append(keys, r.key)
		}
	}
	m.setMarks(keys)
}

// setMarks marks keys, unless they all are already, when it clears them.
func (m *dashboard) setMarks(keys []string) {
	if len(keys) == 0 {
		return
	}
	all := true
	for _, k := range keys {
		all = all && m.marked[k]
	}
	if m.marked == nil {
		m.marked = map[string]bool{}
	}
	for _, k := range keys {
		if all {
			delete(m.marked, k)
		} else {
			m.marked[k] = true
		}
	}
}

// ask builds one question for every marked row that offers key. It explains
// instead when key is a decision that none of them offers.
func (m dashboard) ask(key string) (*prompt, string) {
	marked := m.markedRows()
	var acts []action
	var names []string
	workers := map[string]bool{}
	for _, r := range marked {
		if i := slices.IndexFunc(r.actions, func(a action) bool { return a.key == key }); i >= 0 {
			acts = append(acts, r.actions[i])
			names = append(names, r.name())
			if w := r.actions[i].worker; w != "" {
				workers[w] = true
			}
		}
	}
	if len(acts) == 0 {
		for _, r := range m.screen.rows {
			for _, a := range r.actions {
				if a.key == key {
					return nil, fmt.Sprintf("None of the %d marked can %s", len(marked), a.verb)
				}
			}
		}
		return nil, ""
	}
	a := acts[0]
	if len(acts) == 1 {
		return &prompt{ask: a.ask, input: a.input, list: a.list, actions: acts}, ""
	}
	list := strings.Join(names[:min(4, len(names))], ", ")
	if len(names) > 4 {
		list += fmt.Sprintf(" and %d more", len(names)-4)
	}
	// One key can mean different decisions on different kinds of row.
	var verbs []string
	count := map[string]int{}
	input := ""
	for _, x := range acts {
		if count[x.verb] == 0 {
			verbs = append(verbs, x.verb)
		}
		count[x.verb]++
		if input == "" {
			input = x.input
		}
	}
	var parts []string
	for _, v := range verbs {
		parts = append(parts, fmt.Sprintf("%s %d", v, count[v]))
	}
	ask := fmt.Sprintf("%s marked: %s?", capitalize(strings.Join(parts, " and ")), list)
	if skipped := len(marked) - len(acts); skipped > 0 {
		ask += fmt.Sprintf(" %d other marked can't and are left alone.", skipped)
	}
	if len(workers) > 0 {
		ask += fmt.Sprintf(" Starts %d worker(s), one per flow, which keep going if you quit.", len(workers))
	}
	var all []string
	for _, x := range acts {
		all = append(all, x.list...)
	}
	return &prompt{ask: ask, input: input, list: all, actions: acts}, ""
}

// close puts the question away, with its list.
func (m *dashboard) close() {
	if m.confirm.list != nil {
		m.text = nil
	}
	m.confirm = nil
}

// showList opens the list a question is about as text.
func (m *dashboard) showList() {
	if l := m.confirm.list; l != nil {
		m.title, m.offset = m.confirm.actions[0].verb, 0
		m.text = m.wrap(l)
	}
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// carryOut runs what the operator agreed to, one row at a time, and reports
// how it went. Marks are cleared, since the rows are about to change.
func (m *dashboard) carryOut(p prompt) tea.Cmd {
	m.busy = true
	m.message = "Working: " + p.actions[0].verb
	if len(p.actions) > 1 {
		m.message += fmt.Sprintf(" (%d)", len(p.actions))
		m.marked = nil
	}
	ctx := m.ctx
	return func() tea.Msg {
		var done []string
		var failed []string
		tickets := false
		started := map[string]bool{}
		for _, a := range p.actions {
			if a.worker != "" {
				if started[a.worker] {
					continue
				}
				started[a.worker] = true
			}
			tickets = tickets || a.tickets
			msg, err := a.do(ctx, p.text)
			if err != nil {
				failed = append(failed, err.Error())
			} else {
				done = append(done, msg)
			}
		}
		return decision{summarize(p.actions[0].verb, done, failed), tickets}
	}
}

// summarize reports one result as it is, and several as counts with the
// first failure, which is usually the one to act on.
func summarize(verb string, done, failed []string) string {
	switch {
	case len(done)+len(failed) == 1 && len(failed) == 1:
		return failed[0]
	case len(done)+len(failed) == 1:
		return done[0]
	case len(failed) == 0:
		return fmt.Sprintf("%s: %d done", capitalize(verb), len(done))
	}
	return fmt.Sprintf("%s: %d done, %d failed. First: %s", capitalize(verb), len(done), len(failed), failed[0])
}
