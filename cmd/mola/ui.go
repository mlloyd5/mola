package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/workspace"
)

var screens = []string{"Live", "Flows", "Runs", "Inbox", "Experiments", "Pools"}

type entry struct {
	run                string
	key, label, detail string
	candidate          *store.Candidate
}

type snapshot struct {
	run  string
	tab  int
	rows []entry
	at   time.Time
	err  error
}
type refresh struct{ at time.Time }
type decision struct{ message string }
type dashboard struct {
	run                     string
	ctx                     context.Context
	eng                     *engine.Engine
	screen                  snapshot
	tab, pos, width, height int
	selected                string
	loading, busy           bool
	message                 string
	confirm                 *store.Candidate
	patch                   []string
	offset                  int
}

func cmdUI(ctx context.Context, e *engine.Engine, args []string) error {
	if len(args) != 0 {
		return fmt.Errorf("usage: mola ui")
	}
	m := dashboard{ctx: ctx, eng: e, width: 90, height: 24, loading: true}
	_, err := tea.NewProgram(m, tea.WithContext(ctx), tea.WithoutSignalHandler()).Run()
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func (m dashboard) Init() tea.Cmd {
	return func() tea.Msg {
		s := snapshot{tab: m.tab, at: time.Now(), run: m.run}
		s.err = s.read(m.ctx, m.eng)
		return s
	}
}
func tickUI(at time.Time) tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return refresh{at} })
}
func (m *dashboard) load() tea.Cmd {
	if m.loading {
		return nil
	}
	m.loading = true
	return m.Init()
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
			cmd = m.load()
		}
	case snapshot:
		m.loading = false
		if v.tab != m.tab || v.run != m.run {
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
	case tea.KeyPressMsg:
		key := v.String()
		if key == "ctrl+c" || key == "q" {
			return m, tea.Quit
		}
		if m.confirm != nil {
			c := *m.confirm
			m.confirm = nil
			if key == "y" {
				m.busy = true
				m.message = "Verifying " + c.Attempt
				cmd = func() tea.Msg {
					result, err := m.eng.Promote(m.ctx, c.RunID, c.Seq)
					if err != nil {
						return decision{err.Error()}
					}
					return decision{"Accepted " + result.Attempt}
				}
			}
			break
		}
		if m.patch != nil {
			switch key {
			case "esc", "d":
				m.patch = nil
			case "j", "down":
				m.offset = min(len(m.patch)-1, m.offset+1)
			case "k", "up":
				m.offset = max(0, m.offset-1)
			}
			break
		}
		switch key {
		case "tab", "right", "left", "shift+tab", "1", "2", "3", "4", "5", "6":
			switch key {
			case "left", "shift+tab":
				m.tab = (m.tab + len(screens) - 1) % len(screens)
			case "tab", "right":
				m.tab = (m.tab + 1) % len(screens)
			default:
				m.tab = int(key[0] - '1')
			}
			m.pos, m.selected, m.run = 0, "", ""
			m.screen = snapshot{tab: m.tab}
			cmd = m.load()
		case "j", "down":
			m.selectRow(m.pos + 1)
		case "k", "up":
			m.selectRow(m.pos - 1)
		case "enter":
			if len(m.screen.rows) != 0 && m.screen.rows[m.pos].run != "" {
				m.run = m.screen.rows[m.pos].run
				m.pos, m.selected = 0, ""
				m.screen = snapshot{tab: m.tab, run: m.run}
				cmd = m.load()
			}
		case "esc":
			if m.run != "" {
				m.selected, m.run = m.run, ""
				m.screen = snapshot{tab: m.tab}
				cmd = m.load()
			}
			if !m.busy {
				m.message = ""
			}
		case "d", "p":
			if len(m.screen.rows) == 0 || m.busy {
				break
			}
			c := m.screen.rows[m.pos].candidate
			if c == nil {
				break
			}
			if key == "p" {
				if c.Winner && c.Experiment != "" && c.PromotedAt == "" && c.Error == "" {
					m.confirm = c
				}
				break
			}
			if c.Patch == "" {
				break
			}
			data, err := workspace.ReadPatch(c.Patch, c.PatchSHA256)
			if err != nil {
				m.message = err.Error()
				break
			}
			m.patch = strings.Split(string(data), "\n")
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
	if m.width < 65 {
		tabs = accent.Render(fmt.Sprintf(" %d / %s", m.tab+1, screens[m.tab]))
	}
	add(tabs)
	if m.run != "" {
		add(" " + displayName(m.run))
	} else {
		add("")
	}
	page := max(1, m.height-7)
	detail := ""
	footer := " ↑↓ select   ←→ tabs   q quit"
	if m.run != "" {
		footer += "   esc back"
	} else if m.tab == 0 || m.tab == 2 {
		footer += "   enter timeline"
	}
	switch {
	case m.patch != nil:
		for _, line := range m.patch[m.offset:min(len(m.patch), m.offset+page)] {
			add(" " + displayName(line))
		}
		footer = " ↑↓ scroll   esc close verified patch   q quit"
	case m.screen.err != nil:
		add(" " + displayName(m.eng.Store.Secrets.Redact(m.screen.err.Error())))
	case len(m.screen.rows) == 0:
		if m.screen.at.IsZero() {
			add(" Reading local state…")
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
				if c := row.candidate; c != nil && c.Patch != "" {
					footer += "   d patch"
					if c.Experiment != "" && c.Winner && c.PromotedAt == "" && c.Error == "" {
						footer += "   p promote"
					}
				}
			} else {
				add("   " + label)
			}
		}
	}
	for len(lines) < m.height-3 {
		add("")
	}
	add(muted.Render(" " + detail))
	hint := m.eng.Store.Secrets.Redact(m.message)
	if m.confirm != nil {
		hint = "Verify and promote " + m.confirm.Attempt + "? y / any other key cancels"
	}
	add(accent.Render(" " + displayName(hint)))
	add(muted.Render(footer))
	v := tea.NewView(strings.Join(lines[:min(len(lines), m.height)], "\n"))
	v.AltScreen = true
	return v
}
