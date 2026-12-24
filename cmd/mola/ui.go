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
	confirm                 *action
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

// page is how many rows or lines of text fit on screen.
func (m dashboard) page() int { return max(1, m.height-7) }

// textEnd reports whether the last line of the text is on screen.
func (m dashboard) textEnd() bool { return m.offset+m.page() >= len(m.text) }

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
	case tea.KeyPressMsg:
		key := v.String()
		if key == "ctrl+c" || key == "q" {
			return m, tea.Quit
		}
		if m.confirm != nil {
			a := *m.confirm
			if a.list != nil && (m.scroll(key) || key == "y" && !m.textEnd()) {
				break // y waits until every listed line has been on screen
			}
			m.confirm = nil
			if a.list != nil {
				m.text = nil
			}
			if key == "y" {
				m.busy = true
				m.message = "Working: " + a.verb
				cmd = func() tea.Msg {
					msg, err := a.run(m.ctx)
					if err != nil {
						msg = err.Error()
					}
					return decision{msg, a.tickets}
				}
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
		if !m.busy {
			if i := slices.IndexFunc(row.actions, func(a action) bool { return a.key == key }); i >= 0 {
				if row.actions[i].judges && m.changed(row) {
					m.message = row.title + " changed since you read it; press enter to read it again"
					break
				}
				m.confirm = &row.actions[i]
				if l := m.confirm.list; l != nil {
					m.title, m.offset = m.confirm.verb, 0
					m.text = m.wrap(l)
				}
				break
			}
		}
		switch key {
		case "tab", "right", "left", "shift+tab", "1", "2", "3", "4", "5", "6", "7", "8":
			switch key {
			case "left", "shift+tab":
				m.tab = (m.tab + len(screens) - 1) % len(screens)
			case "tab", "right":
				m.tab = (m.tab + 1) % len(screens)
			default:
				m.tab = int(key[0] - '1')
			}
			m.run = ""
			if !m.busy {
				m.message = ""
			}
			cmd = m.show()
		case "o":
			if m.tab > tabWork && m.nextProject() {
				m.run = ""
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
	detail := ""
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
		start := max(0, min(m.pos-page/2, len(m.screen.rows)-page))
		for i := start; i < min(len(m.screen.rows), start+page); i++ {
			row := m.screen.rows[i]
			label := displayName(row.label)
			if i == m.pos {
				add(highlight.Render(" › " + label + " "))
				detail = displayName(row.detail)
				footer = rowKeys(row, m.run == "" && m.tab <= tabWork) + footer
			} else {
				add("   " + label)
			}
		}
	}
	for len(lines) < m.height-3 {
		add("")
	}
	hint := m.eng.Store.Secrets.Redact(m.message)
	if m.confirm != nil {
		// Never cut off a question: it can use both lines.
		ask := strings.Split(ansi.Wrap(displayName(m.confirm.ask), max(20, m.width-2), ""), "\n")
		detail, hint = "", ask[0]
		if len(ask) > 1 {
			detail, hint = ask[0], strings.Join(ask[1:], " ")
		}
		footer = " y yes   any other key cancels"
		if m.confirm.list != nil && !m.textEnd() {
			footer = " ↓ read the rest, then y   esc cancels"
		} else if m.confirm.list != nil {
			footer = " ↑↓ scroll   y yes   esc cancels"
		}
	}
	add(muted.Render(" " + detail))
	add(accent.Render(" " + displayName(hint)))
	add(muted.Render(footer))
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
