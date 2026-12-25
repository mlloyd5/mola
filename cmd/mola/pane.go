package main

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// paneWidth is the terminal width from which the selected row's text stands
// beside the list. Below it, enter opens the same text.
const paneWidth = 110

// paned reports whether the pane is on screen. A text has the screen to itself.
func (m dashboard) paned() bool {
	return m.width >= paneWidth && m.height >= shortScreen && m.text == nil && m.screen.err == nil && len(m.rows()) > 0
}

// listWidth is how much of the screen the list gets.
func (m dashboard) listWidth() int {
	if !m.paned() {
		return m.width
	}
	return m.width * 11 / 20
}

// found is what was read about a row, and the version of the row it is about.
type found struct {
	key, version string
	lines        []string
}

// evidenceKey names a row across screens and timelines.
func (m dashboard) evidenceKey(r entry) string {
	return strings.Join([]string{m.eng.Project.Dir, m.run, fmt.Sprint(m.tab), r.key}, "\x00")
}

// look reads what the selected row's text needs besides the row itself, once
// for each version of it and only while it can be seen.
func (m *dashboard) look() tea.Cmd {
	rows := m.rows()
	if len(rows) == 0 || m.pos >= len(rows) || rows[m.pos].more == nil || !m.paned() && !m.reads(rows[m.pos]) {
		return nil
	}
	r := rows[m.pos]
	f := found{key: m.evidenceKey(r), version: r.version() + "\x00" + r.fresh}
	if m.finding == f.key+"\x00"+f.version || m.evidence[f.key].version == f.version {
		return nil
	}
	m.finding = f.key + "\x00" + f.version
	ctx := m.ctx
	return func() tea.Msg {
		f.lines = r.more(ctx)
		return f
	}
}

// keep remembers what was read, and shows it if its row's text is open.
func (m *dashboard) keep(f found) {
	if m.finding == f.key+"\x00"+f.version {
		m.finding = ""
	}
	// Shared by copies of the dashboard, so it is replaced and not changed.
	next := map[string]found{f.key: f}
	for k, v := range m.evidence {
		if len(next) < 50 && k != f.key {
			next[k] = v
		}
	}
	m.evidence = next
	if m.open != nil && m.evidenceKey(*m.open) == f.key {
		m.text = m.wrap(m.textOf(*m.open), m.width)
		m.offset = min(m.offset, max(0, len(m.text)-1))
	}
}

// reads reports whether r's text is open.
func (m dashboard) reads(r entry) bool { return m.open != nil && m.open.key == r.key }

// textOf is everything there is to read about a row. What had to be looked up
// comes after the first lines, which say how the row stands.
func (m dashboard) textOf(r entry) []string {
	text := r.text
	if text == nil {
		text = r.about
	}
	if text == nil {
		text = []string{strings.Join(strings.Fields(r.label), " ")}
		if r.detail != "" {
			text = append(text, "", oneLine(r.detail))
		}
	}
	if r.more == nil {
		return text
	}
	extra := []string{"reading…"}
	if f, ok := m.evidence[m.evidenceKey(r)]; ok {
		extra = f.lines
	}
	at := min(r.head, len(text))
	if r.head == 0 {
		at = len(text)
	}
	out := append([]string{}, text[:at]...)
	if len(extra) > 0 {
		out = append(append(out, ""), extra...)
	}
	return append(out, text[at:]...)
}

// pane draws the text of the selected row, height lines of it.
func (m dashboard) pane(width, height int) []string {
	lines := m.wrap(m.textOf(m.rows()[m.pos]), width)
	if len(lines) > height {
		lines = append(lines[:max(0, height-1):max(0, height-1)], "… "+m.rest())
	}
	lines[0] = m.colors().accent.Render(lines[0])
	return lines
}

// rest names the key that shows all of the selected row's text.
func (m dashboard) rest() string {
	if r := m.rows()[m.pos]; !r.readable() && (r.run != "" && m.run == "" || r.tab != 0) {
		return "enter opens it"
	}
	return "enter reads the rest"
}
