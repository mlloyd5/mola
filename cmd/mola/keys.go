package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// noKey is a key that means something on rows like this one, and why it
// does nothing on this one now.
type noKey struct{ key, verb, why string }

// why is the reason that key does nothing on r, or "".
func (r entry) why(key string) string {
	for _, n := range r.cannot {
		if n.key == key {
			return n.why
		}
	}
	return ""
}

// home reports whether the open screen covers every project.
func (m dashboard) home() bool { return m.tab <= tabPlans }

// rows are those that the filter lets through.
func (m dashboard) rows() []entry {
	if m.filter == "" || m.run != "" {
		return m.screen.rows
	}
	return filtered(m.screen.rows, m.filter)
}

// filtered keeps the rows that have every word of filter, with the headings
// above them. The name of a heading counts for the rows under it, so that a
// project's or a plan's name shows all it has.
func filtered(rows []entry, filter string) []entry {
	words := strings.Fields(strings.ToLower(filter))
	has := func(i int, above []int) bool {
		text := rows[i].label
		for _, a := range above {
			text += "\n" + cmp.Or(rows[a].names, rows[a].label)
		}
		text = strings.ToLower(text)
		return !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(text, w) })
	}
	keep := make([]bool, len(rows))
	var above []int // the headings of row i, outermost first
	for i, r := range rows {
		for len(above) > 0 && rows[above[len(above)-1]].level >= r.level {
			above = above[:len(above)-1]
		}
		if has(i, above) {
			keep[i] = true
			for _, a := range above {
				keep[a] = true
			}
		}
		above = append(above, i)
	}
	var out []entry
	for i, r := range rows {
		if keep[i] {
			out = append(out, r)
		}
	}
	return out
}

// typeFilter handles a key while the filter is typed.
func (m *dashboard) typeFilter(v tea.KeyPressMsg) {
	switch v.String() {
	case "enter":
		m.typing = false
	case "esc":
		m.typing, m.filter = false, ""
	case "backspace":
		if r := []rune(m.filter); len(r) > 0 {
			m.filter = string(r[:len(r)-1])
		}
	case "ctrl+u":
		m.filter = ""
	case "up":
		m.selectRow(m.pos - 1)
		return
	case "down":
		m.selectRow(m.pos + 1)
		return
	default:
		if v.Text == "" {
			return
		}
		m.filter += v.Text
	}
	m.reselect()
}

// reselect finds the selected row again after the list has changed.
func (m *dashboard) reselect() {
	if i := slices.IndexFunc(m.rows(), func(r entry) bool { return r.key == m.selected }); i >= 0 {
		m.pos = i
	}
	m.selectRow(m.pos)
}

// place says what the list shows: which project, when it was read and what
// it was narrowed to.
func (m dashboard) place() string {
	where := ""
	if m.home() && m.run == "" {
		where = " all projects · tickets "
		if m.board == nil {
			where += "reading…"
		} else {
			where += "read " + m.board.oldest().Local().Format("15:04:05")
		}
	} else if name := m.project(); name != "" {
		where = " " + displayName(name)
	}
	if m.run != "" {
		return where + "  " + displayName(m.run)
	}
	if m.typing || m.filter != "" {
		cursor := ""
		if m.typing {
			cursor = "█"
		}
		where = fmt.Sprintf(" /%s%s  %d of %d rows ·", displayName(m.filter), cursor, len(m.rows()), len(m.screen.rows)) + where
	}
	return where
}

// hints are the keys for the state the list is in, the most useful first.
func (m dashboard) hints() string {
	if m.typing {
		return " type to filter   enter keep it   esc clear"
	}
	general := " ↑↓ select   ←→ tabs   q quit"
	switch {
	case m.run != "":
		return " enter read   esc back  " + general
	case m.filter != "":
		general = " esc clear filter  " + general
	default:
		general = " / filter  " + general
	}
	if !m.home() && len(m.sites) > 1 {
		general = " o next project  " + general
	}
	rows := m.rows()
	if len(rows) == 0 {
		return general
	}
	if marks := m.markedRows(); len(marks) > 0 {
		return markKeys(marks, m.hidden()) + " esc unmark  " + general
	}
	if slices.ContainsFunc(rows, entry.markable) {
		general = " space/* mark  " + general
	}
	return rowKeys(rows[m.pos]) + general
}

// footer is the hints, cut so that ? always stays in view.
func (m dashboard) footer() string {
	const help = "  ? keys"
	if m.typing {
		return m.hints()
	}
	keys := ansi.Truncate(m.hints(), max(0, m.width-ansi.StringWidth(help)), "…")
	return keys + help
}

// rowKeys puts what the selected row offers ahead of the general keys, which
// matter less on a narrow terminal.
func rowKeys(r entry) string {
	var keys string
	for _, a := range r.actions {
		keys += " " + a.key + " " + a.verb + "  "
	}
	if c := r.candidate; c != nil && c.Patch != "" {
		keys += " d patch  "
	}
	return keys + " enter " + opens(r) + "  "
}

// readable rows have a text of their own, which enter opens before a timeline.
func (r entry) readable() bool { return r.text != nil || r.about != nil }

// opens says what enter does on r.
func opens(r entry) string {
	switch {
	case r.readable():
		return "read"
	case r.tab != 0:
		return "open"
	case r.run != "":
		return "timeline"
	}
	return "read"
}

// help lists every key that does something here, and why others don't.
func (m dashboard) help() []string {
	var out []string
	line := func(key, what string) { out = append(out, fmt.Sprintf("  %-9s %s", key, what)) }
	marks := m.markedRows()
	if rows := m.rows(); m.run == "" && len(marks) > 0 {
		what := fmt.Sprintf("The %d marked rows", len(marks))
		if n := m.hidden(); n > 0 {
			what += fmt.Sprintf(", %d of them hidden by the filter", n)
		}
		out = append(out, what)
		for _, k := range offered(marks) {
			line(k.key, k.verb)
		}
		line("esc", "unmark them")
		out = append(out, "")
	} else if len(rows) > 0 {
		r := rows[m.pos]
		out = append(out, "This row: "+strings.Join(strings.Fields(r.label), " "))
		for _, a := range r.actions {
			what := a.verb
			if a.about != "" {
				what += ": " + a.about
			}
			line(a.key, what)
		}
		if c := r.candidate; c != nil && c.Patch != "" {
			line("d", "patch: read what it changes")
		}
		line("enter", map[string]string{"read": "read it", "open": "open that screen", "timeline": "its steps, calls and hooks"}[opens(r)])
		if r.readable() && r.run != "" && m.run == "" {
			line("t", "the timeline of its run")
		}
		if len(r.cannot) > 0 {
			out = append(out, "", "Not now")
			for _, n := range r.cannot {
				line(n.key, n.verb+": "+n.why)
			}
		}
		out = append(out, "")
	}
	out = append(out, "This list")
	if m.run != "" {
		line("esc", "back to the list")
	} else {
		line("space", "mark a row, or all under a heading, for keys to act on")
		line("*", "mark every row that has a decision, or none")
		line("/", "show only rows with some words; esc shows all again")
		if m.home() {
			line("g", "read tickets again now")
		} else if len(m.sites) > 1 {
			line("o", "the next project")
		}
	}
	out = append(out, "", "Everywhere")
	line("↑↓ j k", "move, or scroll a text")
	line("1 to 9", "a screen; ←→ and tab go to the one beside it")
	line("y", "yes to a question; any other key is no")
	line("esc", "close, clear or go back")
	line("q", "quit; workers you started go on")
	return out
}
