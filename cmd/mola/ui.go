package main

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/workspace"
)

var screens = []string{"Attention", "Work", "Plans", "Live", "Flows", "Runs", "Inbox", "Experiments", "Pools"}

// Attention, Work and Plans cover every project; the rest show one at a time.
const (
	tabAttention = iota
	tabWork
	tabPlans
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
	names              string // what a heading is called, if its label says more: the filter reads it for the rows under it
	narrow             string // the label for a narrow list, the columns worth most first
	candidate          *store.Candidate
	eng                *engine.Engine // the row's project, if not the dashboard's
	tab                int            // screen that enter opens, if not 0
	title              string
	text               []string // a ticket to read
	actions            []action
	cannot             []noKey  // keys that rows like this one offer at other times
	word               string   // the label's state word, which gets a color
	tail               string   // time and cost, which no width cuts off
	level              int      // how deep under a heading it is
	about              []string // what enter reads on a row that isn't a ticket
	// more reads what else its text says, when the operator looks at it. It is
	// read again when fresh changes, and goes after the first head lines, or at
	// the end if that is 0.
	more  func(context.Context) []string
	fresh string
	head  int
	// ticket names the row's ticket, the same on every screen, and rev is
	// the version of it that text and actions were made from.
	ticket, rev string
	state       string   // a ticket's state and flow
	members     []string // rows that space marks along with this one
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
	need  int // how many rows Attention has
}
type refresh struct{ at time.Time }
type dashboard struct {
	run                     string
	ctx                     context.Context
	eng                     *engine.Engine
	sites                   []*site
	board                   *board
	reading                 int // readings of tickets under way
	screen                  snapshot
	tab, pos, width, height int
	selected, back          string // row keys: current, and to return to
	loading, busy           bool
	leaving                 bool // q was pressed while busy
	light                   bool // the terminal's background is
	message                 string
	asking                  int  // numbers the questions that had to be read first
	waiting                 bool // for the latest of them
	filter                  string
	typing                  bool   // into the filter
	open                    *entry // whose text is shown, if it is a row's
	evidence                map[string]found
	finding                 string // what is being read into it
	confirm                 *prompt
	marked                  map[string]mark // rows chosen with space, by key
	dropped                 []string        // names of marks that a refresh dropped, latest first
	lost                    bool            // it dropped the last one, and no row was chosen since
	title                   string
	text                    []string // a patch or ticket, shown instead of rows
	offset                  int
	seen                    map[string]string // entry.ticket to the rev whose text was opened
}

func cmdUI(ctx context.Context, e *engine.Engine, temp bool, args []string) error {
	if _, err := plainArgs(args, 0, 0, "ui"); err != nil {
		return err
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
	m := dashboard{ctx: ctx, eng: e, sites: sites, width: 90, height: 24, loading: true, reading: 1}
	_, err = tea.NewProgram(m, tea.WithContext(ctx), tea.WithoutSignalHandler()).Run()
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func (m dashboard) Init() tea.Cmd {
	return tea.Batch(m.read(), m.readBoard(), tea.RequestBackgroundColor)
}

func (m dashboard) read() tea.Cmd {
	return func() tea.Msg {
		s := snapshot{tab: m.tab, at: time.Now(), run: m.run, eng: m.eng, sites: m.sites, board: m.board}
		s.err = s.read(m.ctx, m.eng)
		// The window title counts these on every screen.
		if s.need = len(s.rows); s.tab != tabAttention || s.run != "" {
			all := snapshot{at: s.at, sites: s.sites, board: s.board}
			all.attention(m.ctx)
			s.need = len(all.rows)
		}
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
	m.screen = snapshot{tab: m.tab, run: m.run, need: m.screen.need}
	return m.load()
}

// loadTickets reads tickets again unless a reading is under way.
func (m *dashboard) loadTickets() tea.Cmd {
	if m.reading > 0 {
		return nil
	}
	return m.startReading()
}

// startReading reads tickets whatever else is under way; readings merge.
func (m *dashboard) startReading() tea.Cmd {
	m.reading++
	return m.readBoard()
}

// changed reports whether the operator read a ticket (see entry.ticket) and it
// has changed since, to rev. The row follows every refresh, so the ticket's own
// guard compares with what is on the row now, not with what they read.
func (m dashboard) changed(ticket, rev string) bool {
	read, ok := m.seen[ticket]
	return ok && ticket != "" && read != rev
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

// wrap fits lines to width columns, with one free on each side.
func (m dashboard) wrap(lines []string, width int) []string {
	return strings.Split(ansi.Wrap(displayLines(lines), max(20, width-2), ""), "\n")
}

// page is how many rows or lines of text fit on screen, over a blank line.
// What stands below them varies: a long question takes lines from the list
// it is about, so it has to be counted before y can trust textEnd.
func (m dashboard) page() int { return max(1, m.height-5-len(m.below())) }

// textFits reports whether the screen has room for any of the text.
func (m dashboard) textFits() bool { return m.height-4-len(m.below()) > 0 }

// textEnd reports whether the last line of the text is on screen.
func (m dashboard) textEnd() bool { return m.textFits() && m.offset+m.page() >= len(m.text) }

// shortScreen is the height below which messages get one line, to leave room
// for the rows.
const shortScreen = 12

// below is what stands between the rows and the key hints: the selected
// row's detail and the message, or a question, which is never cut off.
func (m dashboard) below() []string {
	if m.confirm != nil {
		return m.question()
	}
	c := m.colors()
	msg := m.wrapped(m.eng.Store.Secrets.Redact(m.notice()))
	most := 3
	if m.height < shortScreen {
		most = 1
	}
	if len(msg) > most {
		msg = append(msg[:most-1:most-1], strings.Join(msg[most-1:], " "))
	}
	var out []string
	if !m.paned() { // the pane says it in full
		for _, line := range m.detail(len(msg)) {
			out = append(out, c.muted.Render(" "+line))
		}
	}
	for _, line := range msg {
		out = append(out, c.accent.Render(" "+line))
	}
	return out
}

// detail is the selected row's, over a message of msg lines. It wraps onto lines
// that the list leaves empty and never takes one from a row.
func (m dashboard) detail(msg int) []string {
	rows := m.rows()
	if m.text != nil || m.screen.err != nil || len(rows) == 0 {
		return []string{""}
	}
	lines := m.wrapped(oneLine(rows[m.pos].detail))
	// Three lines stand above the list, a blank one and the keys below it.
	if room := max(1, m.height-5-msg-len(rows)); len(lines) > room {
		lines = append(lines[:room-1:room-1], strings.Join(lines[room-1:], " "))
	}
	return lines
}

// question is the open question and the text typed into it, at least two
// lines so that a short one doesn't move the rows.
func (m dashboard) question() []string {
	c := m.colors()
	var out []string
	for _, line := range m.wrapped(m.confirm.ask) {
		out = append(out, c.accent.Render(" "+line))
	}
	if m.confirm.input != "" {
		if m.confirm.note != "" {
			note := " " + capitalize(displayName(m.confirm.note))
			if m.confirm.bad {
				out = append(out, c.bad.Render(note))
			} else {
				out = append(out, c.muted.Render(note))
			}
		}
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
	case m.confirm.bad:
		return " correct the text, then enter   " + cancel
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
		// The last line stops at the bottom, not at the top.
		m.offset = min(max(m.offset, len(m.text)-m.page()), m.offset+1)
	case "k", "up":
		m.offset = max(0, m.offset-1)
	default:
		return false
	}
	return true
}

func (m *dashboard) selectRow(pos int) {
	rows := m.rows()
	m.pos = max(0, min(len(rows)-1, pos))
	if len(rows) > 0 {
		m.selected = rows[m.pos].key
	}
}

// Update handles msg, then reads what the row it leaves selected needs.
func (m dashboard) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.update(msg)
	if look := next.look(); look != nil {
		cmd = tea.Batch(cmd, look)
	}
	return next, cmd
}

func (m dashboard) update(msg tea.Msg) (dashboard, tea.Cmd) {
	var cmd tea.Cmd
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = max(1, v.Width), max(1, v.Height)
		if m.confirm != nil && m.confirm.list != nil {
			m.showList() // wrapped for the old width, its lines could be cut off
		} else if m.open != nil {
			m.text = m.wrap(m.textOf(*m.open), m.width)
			m.offset = min(m.offset, len(m.text)-1)
		}
	case tea.BackgroundColorMsg:
		m.light = !v.IsDark()
	case refresh:
		if v.at == m.screen.at {
			m.follow()
			cmd = m.load()
		}
		// Tickets are a local query, so each tick reads them again; that also
		// retries projects that didn't load.
		// The other screens only count what needs the operator.
		if m.board != nil && (m.home() && m.run == "" || time.Since(m.board.at) > 5*time.Second) {
			cmd = tea.Batch(cmd, m.loadTickets())
		}
	case *board:
		m.reading = max(0, m.reading-1)
		first := m.board == nil
		m.board = m.board.merge(v)
		if m.follow() || first { // the rows so far know nothing of tickets
			cmd = m.load()
		}
	case snapshot:
		m.loading = false
		if v.tab != m.tab || v.run != m.run || v.eng != m.eng {
			cmd = m.load()
			break
		}
		m.screen = v
		m.reselect()
		m.unmarkChanged()
		if cmd = tickUI(v.at); v.board == nil && m.board != nil {
			cmd = m.load() // the first board came while this was read
		}
	case found:
		m.keep(v)
	case asked:
		m.answered(v)
	case edited:
		if v.err != nil {
			m.message = "The editor failed: " + v.err.Error() + ". Set $EDITOR to the one you use"
			break
		}
		cmd = checked(v.eng, v.name)
	case note:
		if !m.busy {
			m.message = string(v)
		}
		cmd = m.startReading()
	case decision:
		m.decided(v)
		if v.tickets {
			// Read now: a reading under way may predate the change.
			cmd = m.startReading()
		}
	case tea.PasteMsg:
		pasted := strings.Join(strings.Fields(v.Content), " ")
		switch {
		case m.typing:
			m.filter += pasted
			m.reselect()
		case m.confirm != nil && m.confirm.input != "":
			p := *m.confirm
			p.typed(p.text + pasted)
			m.confirm = &p
		}
	case tea.KeyPressMsg:
		key := v.String()
		typing := m.confirm != nil && m.confirm.input != ""
		m.stopWaiting() // a question that comes after another key is a surprise
		if key == "ctrl+c" || key == "q" && !typing && !m.typing {
			if m.busy && !m.leaving {
				m.leaving = true
				m.message += ". Press q again to quit now, which can stop it part way"
				break
			}
			return m, tea.Quit
		}
		if m.typing {
			m.typeFilter(v)
			break
		}
		if typing {
			p := *m.confirm
			m.confirm = &p
			switch key {
			case "enter":
				if p.bad || p.list != nil && !m.textEnd() {
					break // the reason is on screen; as with y below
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
					p.typed(string(r[:len(r)-1]))
				}
			case "ctrl+u":
				p.typed("")
			default:
				if v.Text != "" {
					p.typed(p.text + v.Text)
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
			if !m.scroll(key) && (key == "esc" || key == "d" || key == "enter" || key == "?") {
				m.text, m.open = nil, nil
			}
			break
		}
		var row entry
		if rows := m.rows(); len(rows) != 0 {
			row = rows[m.pos]
		}
		if !m.busy {
			p, why := m.ask(key, row)
			switch {
			case p != nil && p.now != nil:
				cmd = p.now()
			case p != nil && p.prepare != nil:
				cmd = m.prepare(p)
			case p != nil:
				m.confirm = p
				m.showList()
			case why != "":
				m.message = why
			}
			if p != nil || why != "" {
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
		case "tab", "right", "left", "shift+tab", "1", "2", "3", "4", "5", "6", "7", "8", "9":
			switch key {
			case "left", "shift+tab":
				m.tab = (m.tab + len(screens) - 1) % len(screens)
			case "tab", "right":
				m.tab = (m.tab + 1) % len(screens)
			default:
				m.tab = int(key[0] - '1')
			}
			m.run, m.filter = "", ""
			m.unmark()
			if !m.busy {
				m.message = ""
			}
			cmd = m.show()
		case "/":
			if m.run == "" {
				m.typing = true
			}
		case "?":
			m.title, m.offset, m.open = "keys", 0, nil
			m.text = m.wrap(m.help(), m.width)
		case "o":
			if !m.home() && m.nextProject() {
				m.run = ""
				m.unmark()
				cmd = m.show()
			}
		case "g":
			if m.home() && m.run == "" {
				cmd = m.loadTickets()
			}
		case "j", "down":
			m.lost = false
			m.selectRow(m.pos + 1)
		case "k", "up":
			m.lost = false
			m.selectRow(m.pos - 1)
		case "enter", "t":
			switch {
			case row.key == "":
			case key == "enter" && row.tab != 0:
				m.tab, m.filter = row.tab, ""
				m.unmark()
				cmd = m.show()
			case key == "enter" && (row.readable() || row.run == "" || m.run != ""):
				m.lost = false // this row was chosen
				m.title, m.offset, m.open = cmp.Or(row.title, "it"), 0, &row
				m.text = m.wrap(m.textOf(row), m.width)
				m.opened(row)
				if !m.busy {
					m.message = ""
				}
			case row.run != "" && m.run == "":
				if row.eng != nil {
					m.eng = row.eng
				}
				m.run, m.back = row.run, row.key
				cmd = m.show()
			}
		case "esc":
			if m.run != "" {
				m.run = ""
				cmd = m.show()
				m.selected = m.back
			} else {
				had := m.markCount() > 0
				m.unmark()
				if had {
					break // the message goes with the next one
				}
				if m.filter != "" {
					m.filter = ""
					m.reselect()
					break
				}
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

func (m dashboard) View() tea.View {
	c := m.colors()
	var lines []string
	add := func(s string) { lines = append(lines, ansi.Truncate(s, m.width, "…")) }
	head := c.accent.Render(" MOLA ") + c.muted.Render(" / mission control    "+m.screen.at.Local().Format(time.TimeOnly))
	if m.screen.need > 0 {
		head += c.warn.Render("    " + m.needs())
	}
	add(head)
	add(m.tabBar())
	add(c.muted.Render(m.place()))
	for _, line := range m.body(m.page()) {
		add(line)
	}
	footer := m.footer()
	switch {
	case m.confirm != nil:
		footer = m.answers()
	case m.text != nil:
		footer = " ↑↓ scroll   esc close " + m.title + "   q quit"
	}
	bottom := append(m.below(), c.muted.Render(footer))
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
	v.WindowTitle = "mola"
	if m.screen.need > 0 {
		v.WindowTitle += ": " + m.needs()
	}
	return v
}

// needs counts what waits for the operator.
func (m dashboard) needs() string {
	if m.screen.need == 1 {
		return "1 needs you"
	}
	return fmt.Sprintf("%d need you", m.screen.need)
}

// body draws the open text, or the list and the pane beside it, in at most
// page lines.
func (m dashboard) body(page int) []string {
	var out []string
	rows := m.rows()
	switch {
	case m.text != nil:
		for _, line := range m.text[m.offset:min(len(m.text), m.offset+page)] {
			out = append(out, " "+displayName(line))
		}
	case m.screen.err != nil:
		return []string{" " + m.colors().bad.Render(displayName(m.eng.Store.Secrets.Redact(m.screen.err.Error())))}
	case len(rows) == 0:
		return strings.Split(" "+strings.ReplaceAll(ansi.Wrap(strings.TrimSpace(m.nothing()), max(20, m.width-2), ""), "\n", "\n "), "\n")
	default:
		start := max(0, min(m.pos-page/2, len(rows)-page))
		shown := rows[start:min(len(rows), start+page)]
		l := fitted(shown, m.listWidth(), m.markCount() > 0)
		for i, r := range shown {
			out = append(out, m.row(r, start+i == m.pos, l))
		}
		if m.paned() {
			return m.beside(out, l.width, page)
		}
	}
	return out
}

// beside puts the pane to the right of the list.
func (m dashboard) beside(list []string, width, height int) []string {
	bar := m.colors().muted.Render("│")
	pane := m.pane(m.width-width-1, height)
	out := make([]string, height)
	for i := range out {
		left, right := "", ""
		if i < len(list) {
			left = list[i]
		}
		if i < len(pane) {
			right = " " + pane[i]
		}
		out[i] = fit(left, width) + bar + right
	}
	return out
}

// nothing says why there are no rows, and where to start.
func (m dashboard) nothing() string {
	switch {
	case m.screen.at.IsZero():
		return " Reading local state…"
	case m.filter != "" && len(m.screen.rows) > 0:
		return " No row has “" + displayName(m.filter) + "”. esc shows all again."
	case m.run != "":
		return " This run has no steps yet."
	case m.tab == tabAttention && m.board == nil:
		return " Nothing local needs you. Reading tickets…"
	}
	switch m.tab {
	case tabAttention:
		return " Nothing needs you." + m.firstStep()
	case tabLive:
		return " Nothing is running. n starts a ticket on Work or Plans, and a flow on Flows."
	case tabRuns:
		return " No runs yet. n starts a ticket on Work or Plans, and a flow on Flows."
	case tabInbox:
		return " No events yet. They arrive when a triggered flow is polled, or under mola serve."
	case tabExperiments:
		return " No experiments yet. A parallel step with an experiment writes them here."
	case tabPools:
		return " No agent pools in mola.yaml."
	}
	return " No entries."
}

// firstStep points an operator with nothing to decide to the plans that have no
// tickets yet: only an applied plan has anything on Attention.
func (m dashboard) firstStep() string {
	var names, broken []string
	for _, s := range m.sites {
		names = append(names, m.board.sites[s].unapplied(false)...)
		broken = append(broken, m.board.sites[s].unapplied(true)...)
	}
	switch len(names) {
	case 0:
		if len(broken) > 0 {
			return " " + displayName(some(broken)) + " can't become tickets yet: 3 Plans shows the errors in the file."
		}
		return ""
	case 1:
		return " The plan " + displayName(names[0]) + " isn't applied yet: 3 opens Plans, where a makes it tickets."
	}
	return fmt.Sprintf(" %d plans aren't applied yet: 3 opens Plans, where a makes one tickets.", len(names))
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
