package main

import (
	"fmt"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/mlloyd5/mola/internal/store"
)

// palette is the dashboard's colors. Color only repeats what a word or a sign
// on the same line says, so the dashboard also works without it.
type palette struct {
	accent, muted, highlight lipgloss.Style
	bad, warn, good          lipgloss.Style
}

func newPalette(accent, muted, onHighlight, highlight, bad, warn, good string) palette {
	in := func(c string) lipgloss.Style { return lipgloss.NewStyle().Foreground(lipgloss.Color(c)) }
	return palette{accent: in(accent).Bold(true), muted: in(muted), highlight: in(onHighlight).Bold(true).Background(lipgloss.Color(highlight)),
		bad: in(bad).Bold(true), warn: in(warn), good: in(good)}
}

var (
	onDark  = newPalette("#67E8C4", "#929BB2", "#F0F4FF", "#30395E", "#FF8A80", "#F2C572", "#8FD694")
	onLight = newPalette("#00695C", "#5A6072", "#1A2140", "#D6DEFA", "#B3261E", "#7A4F00", "#1E6B2B")
)

// colors are for a dark background until the terminal says that it is light.
func (m dashboard) colors() palette {
	if m.light {
		return onLight
	}
	return onDark
}

// tone is the style for a state word.
func (p palette) tone(word string) (lipgloss.Style, bool) {
	switch word {
	case workCut, workFailed, "broken", "stale", "quarantined", "has errors", "limit", "file gone", store.HookRefused, "error":
		return p.bad, true
	case workReview, workUnapproved, workSpent, workUnrouted, "ready", "changed", "not applied", "winner", "council", "approval", store.Stopping, "done":
		return p.warn, true
	case workRunning, "active", "finishing", store.StatusSucceeded, "accepted", "ok", "pass":
		return p.good, true
	}
	return p.muted, false
}

// tint colors the row's state word where it first stands in label.
func (p palette) tint(label, word string) string {
	style, ok := p.tone(word)
	before, after, found := strings.Cut(label, word)
	if word == "" || !ok || !found {
		return label
	}
	return before + style.Render(word) + after
}

// spent is how long something took and what it cost, in columns that line up.
// A "+?" follows a cost that some call didn't report.
func spent(d time.Duration, cost float64, known bool) string {
	out := fmt.Sprintf("%8s %8s", d, dollars(cost, true))
	if !known {
		return out + "+?"
	}
	return out + "  "
}

// dollars is a cost, with a "+?" if some call didn't report its own.
func dollars(cost float64, known bool) string {
	if !known {
		return fmt.Sprintf("$%.4f+?", cost)
	}
	return fmt.Sprintf("$%.4f", cost)
}

// tabBar names every screen, with the open one in brackets.
func (m dashboard) tabBar() string {
	c := m.colors()
	for _, gap := range []string{" ", ""} {
		var b strings.Builder
		for i, title := range screens {
			label := fmt.Sprintf("%d %s", i+1, title)
			switch {
			case i == m.tab:
				b.WriteString(c.highlight.Render("[" + label + "]"))
			case i == m.tab+1 && gap == "":
				b.WriteString(c.muted.Render(label))
			default:
				b.WriteString(c.muted.Render(" " + label))
			}
			if gap != "" && i != m.tab {
				b.WriteString(gap)
			}
		}
		if bar := b.String(); ansi.StringWidth(bar) <= m.width {
			return bar
		}
	}
	return c.accent.Render(fmt.Sprintf(" %d / %s", m.tab+1, screens[m.tab]))
}

// fit cuts or pads s to exactly width columns.
func fit(s string, width int) string {
	s = ansi.Truncate(s, width, "…")
	return s + strings.Repeat(" ", max(0, width-ansi.StringWidth(s)))
}

// layout is where a list's columns end.
type layout struct {
	width int // of the list
	label int // of the labels that have a tail after them
	blank int // columns that every tail leaves empty before it
	marks bool
	short bool // rows use their narrow labels
}

// narrowList is the width below which the columns worth least make room for
// the names of things. A list beside the pane is narrower than a list alone on
// a small terminal.
const narrowList = 80

// labelIn is what the list calls the row.
func (r entry) labelIn(l layout) string {
	if l.short && r.narrow != "" {
		return displayName(r.narrow)
	}
	return displayName(r.label)
}

// fitted works out the layout of rows. Time and cost are never cut: the label
// before them is.
func fitted(rows []entry, width int, marks bool) layout {
	l := layout{width: width, marks: marks, blank: width, short: width < narrowList}
	tail := 0
	for _, r := range rows {
		if r.tail != "" {
			l.blank = min(l.blank, len(r.tail)-len(strings.TrimLeft(r.tail, " ")))
			l.label = max(l.label, ansi.StringWidth(r.labelIn(l)))
			tail = max(tail, ansi.StringWidth(r.tail))
		}
	}
	if marks {
		l.label += 2
	}
	l.label = max(0, min(l.label, width-3-2-(tail-l.blank)-1))
	return l
}

// row draws one line of the list.
func (m dashboard) row(r entry, selected bool, l layout) string {
	label := r.labelIn(l)
	if l.marks {
		// A column for marks appears only while something is marked.
		if m.isMarked(r) {
			label = "● " + label
		} else {
			label = "  " + label
		}
	}
	if r.tail != "" {
		label = fit(label, l.label) + "  " + strings.TrimRight(r.tail[l.blank:], " ")
	}
	c := m.colors()
	if selected {
		return ansi.Truncate(c.highlight.Render(" › "+label+" "), l.width, "…")
	}
	return ansi.Truncate("   "+c.tint(label, r.word), l.width, "…")
}
