// Package plan reads plan files, checks them, and turns their tasks into
// tickets. A plan is one Markdown file, plans/<name>.md: free text on the
// problem and approach, and a section of tasks with a few lines of settings
// each. A model may have written it, so nothing in it is trusted: hidden
// characters and secrets are refused, and its size is bounded.
package plan

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/printable"
)

// Bounds on a plan. A task's text also has to fit in MOLA_EVENT, which the
// engine leaves empty over 64 KB.
const (
	maxBytes    = 128 << 10
	maxTaskText = 32 << 10
	maxTasks    = 100
	maxTitle    = 200
	maxList     = 20  // labels or files of one task
	maxEntry    = 100 // characters of one of them
)

// Plan is a parsed file.
type Plan struct {
	Name  string // from the file name
	Path  string // relative to the project
	Hash  string // SHA-256 of the file, in hex
	Text  string // the file
	Title string
	// Description is the text above the tasks and any section after them, for
	// the epic. It leaves out the open questions, which are for the operator.
	Description string
	// Questions is the line of the first open question, or 0.
	Questions int
	Tasks     []Task
}

// Task is one task, which becomes one ticket.
type Task struct {
	Key, Title  string
	Type        string // "" is task
	Priority    *int   // nil: the ticket store's default
	After       []string
	Files       []string // what the task expects to change, as patterns
	Labels      []string
	Check       string
	Description string
	Acceptance  string // from "Done when:"
	Line        int    // of its heading

	firstStage bool // the file names no stage, so check added the first one
}

// Problem is something wrong in a plan file.
type Problem struct {
	Line    int // 0: the whole file
	Text    string
	Warning bool // the plan can be applied anyway
}

func (p Problem) String() string {
	s := p.Text
	if p.Warning {
		s = "warning: " + s
	}
	if p.Line > 0 {
		return fmt.Sprintf("line %d: %s", p.Line, s)
	}
	return s
}

// safe makes text that may quote the plan, or a ticket, fit to print.
func safe(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n':
			return ' '
		case printable.Unsafe(r):
			return '?'
		}
		return r
	}, text)
}

// Failed reports whether any problem is more than a warning.
func Failed(ps []Problem) bool {
	for _, p := range ps {
		if !p.Warning {
			return true
		}
	}
	return false
}

// parser walks the lines of a file. Line numbers are 1-based.
type parser struct {
	lines    []string
	code     []bool // inside a fenced block, its fences included
	note     []bool // blank only because a comment was there
	plan     *Plan
	problems []Problem
}

func (p *parser) errorf(line int, format string, args ...any) {
	p.problems = append(p.problems, Problem{Line: line, Text: fmt.Sprintf(format, args...)})
}

func (p *parser) warnf(line int, format string, args ...any) {
	p.problems = append(p.problems, Problem{Line: line, Text: fmt.Sprintf(format, args...), Warning: true})
}

// Parse reads a plan file. It returns nil if the text can't be shown safely or
// is too large, and otherwise what it understood, which is only fit to use
// when no problem is an error.
func Parse(text []byte) (*Plan, []Problem) {
	if len(text) > maxBytes {
		return nil, []Problem{{Text: fmt.Sprintf("the file has %d bytes, and a plan at most %d; split it into several plans", len(text), maxBytes)}}
	}
	s := strings.ReplaceAll(strings.TrimPrefix(string(text), "\ufeff"), "\r\n", "\n")
	if ps := unsafeText(s); len(ps) > 0 {
		return nil, ps
	}
	p := &parser{lines: strings.Split(s, "\n"), plan: &Plan{}}
	p.blocks()
	p.sections(p.front())
	return p.plan, p.problems
}

func hidden(s string) bool { return strings.ContainsFunc(s, printable.Unsafe) }

// unsafeText lists the lines that hold something the operator couldn't see.
func unsafeText(s string) []Problem {
	if !utf8.ValidString(s) {
		return []Problem{{Text: "the file isn't valid UTF-8 text"}}
	}
	var ps []Problem
	for i, line := range strings.Split(s, "\n") {
		at := strings.IndexFunc(line, func(r rune) bool { return r != '\t' && printable.Unsafe(r) })
		if at < 0 {
			continue
		}
		r, _ := utf8.DecodeRuneInString(line[at:])
		ps = append(ps, Problem{Line: i + 1, Text: fmt.Sprintf("a hidden or control character (%U); remove it", r)})
		if len(ps) == 20 {
			break
		}
	}
	return ps
}

var (
	fence   = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})(.*)$")
	heading = regexp.MustCompile(`^ {0,3}(#{1,6})(?:[ \t]+(.*?))?(?:[ \t]+#+)?[ \t]*$`)
	// A heading with no space is plain text to Markdown, which would hide a
	// task inside the one above it.
	unspaced = regexp.MustCompile(`^ {0,3}#{2,3}[^#\s]`)
)

// blocks marks fenced code, in which # starts no heading, and blanks comments
// that start a line: a rendered page doesn't show them, so they are the
// author's notes and an agent mustn't get them unseen.
func (p *parser) blocks() {
	p.code, p.note = make([]bool, len(p.lines)), make([]bool, len(p.lines))
	open, opened, comment := "", 0, 0
	for i, line := range p.lines {
		if comment == 0 {
			m := fence.FindStringSubmatch(line)
			switch {
			case open != "":
				p.code[i] = true
				if m != nil && strings.HasPrefix(m[1], open) && strings.TrimSpace(m[2]) == "" {
					open = ""
				}
				continue
			case m != nil && !(m[1][0] == '`' && strings.Contains(m[2], "`")):
				open, opened, p.code[i] = m[1], i+1, true
				continue
			}
		}
		inside := comment > 0
		for rest := strings.TrimSpace(line); comment > 0 || strings.HasPrefix(rest, "<!--"); {
			if comment == 0 {
				comment, rest = i+1, rest[len("<!--"):]
			}
			_, after, closed := strings.Cut(rest, "-->")
			if !closed {
				p.lines[i] = ""
				break
			}
			comment, rest = 0, strings.TrimSpace(after)
			p.lines[i] = rest
		}
		p.note[i] = p.lines[i] == "" && (inside || line != "")
		if comment == 0 && strings.Contains(p.lines[i], "<!--") {
			p.warnf(i+1, "a comment inside a line goes to the agent, though a rendered page hides it; put it on its own line to leave it out")
		}
	}
	if open != "" {
		p.errorf(opened, "this code block is never closed, so everything after it is code")
	}
	if comment > 0 {
		p.errorf(comment, "this comment is never closed, so everything after it is left out")
	}
}

// front reads the settings between the --- lines at the top and returns the
// index of the line after them.
func (p *parser) front() int {
	end := -1
	if strings.TrimRight(p.lines[0], " \t") == "---" {
		for i := 1; i < len(p.lines); i++ {
			if strings.TrimRight(p.lines[i], " \t") == "---" {
				end = i
				break
			}
		}
	}
	if end < 0 {
		p.errorf(1, "a plan starts with its title between two --- lines: ---, title: What it does, ---")
		return 0
	}
	var f struct {
		Title string `yaml:"title"`
	}
	p.decode(1, end, &f, "title")
	p.plan.Title = strings.TrimSpace(f.Title)
	p.checkTitle(2, p.plan.Title)
	return end + 1
}

func (p *parser) checkTitle(line int, title string) {
	switch {
	case title == "":
		p.errorf(line, "the title is empty")
	case hidden(title):
		// YAML can write any of these as an escape.
		p.errorf(line, "a title must be one line, with no hidden characters")
	case utf8.RuneCountInString(title) > maxTitle:
		p.errorf(line, "the title has more than %d characters; move the rest into the text", maxTitle)
	}
}

// decode reads lines[from:to] as one YAML mapping into v. known lists its
// settings for an unknown one.
func (p *parser) decode(from, to int, v any, known string) {
	// The blank lines make the decoder count lines as the file does.
	src := strings.Repeat("\n", from) + strings.Join(p.lines[from:to], "\n")
	dec := yaml.NewDecoder(strings.NewReader(src))
	dec.KnownFields(true)
	err := dec.Decode(v)
	if errors.Is(err, io.EOF) {
		return // nothing but blank lines and comments
	}
	if err == nil {
		// A second document would be left out without a word.
		if dec.Decode(new(yaml.Node)) != io.EOF {
			p.errorf(from+1, "these settings must be one list of name: value lines")
		}
		return
	}
	var types *yaml.TypeError
	msgs := []string{strings.TrimPrefix(err.Error(), "yaml: ")}
	if errors.As(err, &types) {
		msgs = types.Errors
	}
	for _, m := range msgs {
		line, text := from+1, m
		if at := yamlLine.FindStringSubmatch(m); at != nil {
			// A syntax error can name a line outside the settings.
			line, _ = strconv.Atoi(at[1])
			line, text = min(max(line, from+1), to), at[2]
		}
		if f := unknownField.FindStringSubmatch(text); f != nil {
			text = fmt.Sprintf("unknown setting %q (want %s)", f[1], known)
		}
		if notMapping.MatchString(text) {
			text = fmt.Sprintf("settings are name: value lines (%s); put a blank line before the text", known)
		}
		if v := notNumber.FindStringSubmatch(text); v != nil {
			text = fmt.Sprintf("%q isn't a whole number", v[1])
		}
		p.errorf(line, "%s", text)
	}
}

var (
	notNumber    = regexp.MustCompile("^cannot unmarshal !!\\w+ `(.*)` into int$")
	yamlLine     = regexp.MustCompile(`(?s)^line (\d+): (.*)$`)
	unknownField = regexp.MustCompile(`^field (.+) not found in type `)
	notMapping   = regexp.MustCompile("(?s)^(cannot unmarshal !!(str|seq|int) .*into (plan\\.|struct)|could not find expected ':')")
)

// section is the text under one ## heading, or before the first.
type section struct {
	title     string
	line      int // of the heading
	from, end int // indexes of its lines
}

func (p *parser) sections(start int) {
	all := []section{{line: start + 1, from: start}}
	for i := start; i < len(p.lines); i++ {
		if h := p.heading(i); h != nil && len(h[1]) == 2 {
			all[len(all)-1].end = i
			all = append(all, section{title: h[2], line: i + 1, from: i + 1})
		}
	}
	all[len(all)-1].end = len(p.lines)
	var text []string
	tasks := 0
	for _, s := range all {
		body := p.text(s.from, s.end)
		switch strings.ToLower(s.title) {
		case "tasks":
			if tasks++; tasks > 1 {
				p.errorf(s.line, "a second Tasks section; put every task under the first")
				continue
			}
			p.tasks(s)
		case "open questions":
			p.strayTasks(s, tasks > 0)
			if p.plan.Questions == 0 {
				p.plan.Questions = p.question(s)
			}
		default:
			p.strayTasks(s, tasks > 0)
			if body != "" && s.title != "" {
				body = "## " + s.title + "\n\n" + body
			}
			if body != "" {
				text = append(text, body)
			}
		}
	}
	p.plan.Description = strings.Join(text, "\n\n")
	if len(p.plan.Description) > maxTaskText {
		p.errorf(0, "the text outside the tasks has more than %d KB", maxTaskText>>10)
	}
	if len(p.plan.Tasks) == 0 && tasks == 0 {
		p.errorf(0, "there is no ## Tasks section with a ### key: title heading for each task")
	}
}

// strayTasks reports what looks like part of a task in s, which isn't the
// Tasks section. After the tasks, a ## heading inside one of them cut it off,
// and it would be lost in the epic.
func (p *parser) strayTasks(s section, after bool) {
	const inside = "the heading on line %d ended the tasks; use #### for headings inside a task"
	for i := s.from; i < s.end; i++ {
		h := p.heading(i)
		switch task := h != nil && len(h[1]) == 3 && taskHeading(h[2]); {
		case task && after:
			p.errorf(i+1, "this task would get no ticket, since "+inside, s.line)
		case task:
			p.warnf(i+1, "this looks like a task, but only those under ## Tasks get a ticket")
		case after && !p.code[i] && doneWhen.MatchString(p.lines[i]):
			p.warnf(i+1, "this goes to the epic and not to a task, since "+inside, s.line)
		}
	}
}

func taskHeading(text string) bool {
	key, _, ok := strings.Cut(text, ":")
	return ok && config.PlanWord.MatchString(strings.TrimSpace(key))
}

// heading returns the match for a heading on line i, or nil.
func (p *parser) heading(i int) []string {
	if p.code[i] {
		return nil
	}
	return heading.FindStringSubmatch(p.lines[i])
}

// text is lines[from:to] without the blank lines around them.
func (p *parser) text(from, to int) string {
	for from < to && strings.TrimSpace(p.lines[from]) == "" {
		from++
	}
	for from < to && strings.TrimSpace(p.lines[to-1]) == "" {
		to--
	}
	return strings.Join(p.lines[from:to], "\n")
}

var noQuestion = regexp.MustCompile(`(?i)^[\s*-]*(none|n/a|no)?[\s.]*$`)

// question is the line of the first open question in s, or 0 if there is
// none left.
func (p *parser) question(s section) int {
	for i := s.from; i < s.end; i++ {
		if !noQuestion.MatchString(p.lines[i]) {
			return i + 1
		}
	}
	return 0
}

// tasks splits the section into tasks at its ### headings.
func (p *parser) tasks(s section) {
	first := s.end
	for i := s.from; i < s.end; i++ {
		if !p.code[i] && unspaced.MatchString(p.lines[i]) {
			p.errorf(i+1, "put a space after the # signs, or this heading is read as text")
		}
		h := p.heading(i)
		if h == nil || len(h[1]) != 3 {
			continue
		}
		first = min(first, i)
		end := i + 1
		for end < s.end {
			if h := p.heading(end); h != nil && len(h[1]) == 3 {
				break
			}
			end++
		}
		if len(p.plan.Tasks) == maxTasks {
			p.errorf(i+1, "a plan has at most %d tasks; split it into several plans", maxTasks)
			return
		}
		p.task(h[2], i, end)
	}
	if first == s.end {
		p.errorf(s.line, "no tasks; start each with a line such as ### api: Add the export endpoint")
	} else if p.text(s.from, first) != "" {
		p.warnf(s.line, "the text between ## Tasks and the first task goes in no ticket")
	}
}

// settings are the YAML lines under a task's heading.
type settings struct {
	Type     string              `yaml:"type"`
	Priority *int                `yaml:"priority"`
	After    config.List[string] `yaml:"after"`
	Files    config.List[string] `yaml:"files"`
	Labels   config.List[string] `yaml:"labels"`
	Check    string              `yaml:"check"`
}

const settingNames = "type, priority, after, files, labels, check"

var (
	setting  = regexp.MustCompile(`^(type|priority|after|files|labels|check)[ \t]*:`)
	listItem = regexp.MustCompile(`^[ \t]*-([ \t]|$)`)
	// A line that a list can follow: a setting with no value, or an item.
	listOpen = regexp.MustCompile(`^([a-z]+[ \t]*:[ \t]*(#.*)?|[ \t]*-([ \t].*)?)$`)
	doneWhen = regexp.MustCompile(`(?i)^[*_]*done when[*_]*:[*_]*[ \t]*(.*)$`)
)

// task reads the task whose heading is line at, up to line end.
func (p *parser) task(title string, at, end int) {
	t := Task{Line: at + 1}
	key, rest, ok := strings.Cut(title, ":")
	t.Key, t.Title = strings.TrimSpace(key), strings.TrimSpace(rest)
	if !ok || !config.PlanWord.MatchString(t.Key) {
		p.errorf(t.Line, "a task's heading is ### key: title, with a key of up to 50 lowercase letters, digits and dashes")
	} else {
		p.checkTitle(t.Line, t.Title)
	}
	// Formatters put a blank line after a heading. Reading the settings below
	// it as text would drop them without a word.
	from := at + 1
	for from < end && strings.TrimSpace(p.lines[from]) == "" {
		from++
	}
	if from > at+1 && from < end && !setting.MatchString(p.lines[from]) {
		from = at + 1
	}
	// A comment among the settings doesn't end them: its author sees no gap.
	body := from
	for body < end && (strings.TrimSpace(p.lines[body]) != "" || body > from && p.note[body]) {
		body++
	}
	var s settings
	if body > from {
		p.decode(from, body, &s, settingNames)
		p.strandedSetting(from, body, end)
	}
	t.Type, t.Priority, t.Check = s.Type, s.Priority, s.Check
	t.After = p.list(t.Line, "after", s.After, maxTasks)
	t.Files = p.list(t.Line, "files", s.Files, maxList)
	t.Labels = p.list(t.Line, "labels", s.Labels, maxList)
	done := end
	for i := body; i < end; i++ {
		if !p.code[i] && doneWhen.MatchString(p.lines[i]) {
			done = i
		}
	}
	t.Description = p.text(body, done)
	if done < end {
		p.lines[done] = doneWhen.FindStringSubmatch(p.lines[done])[1]
		t.Acceptance = p.text(done, end)
	}
	if len(t.Description)+len(t.Acceptance) > maxTaskText {
		p.errorf(t.Line, "this task has more than %d KB of text", maxTaskText>>10)
	}
	p.plan.Tasks = append(p.plan.Tasks, t)
}

// strandedSetting refuses text that starts with a setting, or that goes on with
// the list the settings end in. The blank line above it ended the settings, so
// an after: there would order nothing. The settings are lines from to body.
func (p *parser) strandedSetting(from, body, end int) {
	at := body
	for at < end && strings.TrimSpace(p.lines[at]) == "" {
		at++
	}
	if at == end || p.code[at] {
		return
	}
	if m := setting.FindStringSubmatch(p.lines[at]); m != nil {
		p.errorf(at+1, "%s: is below a blank line, so it is text and not a setting; remove the blank line, or start the text with another word", m[1])
		return
	}
	last := body - 1
	for last > from && strings.TrimSpace(p.lines[last]) == "" {
		last-- // a comment
	}
	if listItem.MatchString(p.lines[at]) && listOpen.MatchString(p.lines[last]) {
		p.errorf(at+1, "this list is below a blank line, so it is text and not part of the settings above; remove the blank line, or start the text with a sentence")
	}
}

// list drops repeated entries and checks the size of the others.
func (p *parser) list(line int, name string, from []string, most int) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range from {
		switch {
		case strings.TrimSpace(v) != v || v == "" || hidden(v):
			p.errorf(line, "%s has an empty entry, or one with spaces around it or hidden characters", name)
		case utf8.RuneCountInString(v) > maxEntry:
			p.errorf(line, "%s has an entry of more than %d characters", name, maxEntry)
		case !seen[v]:
			seen[v], out = true, append(out, v)
		}
	}
	if len(out) > most {
		p.errorf(line, "%s has more than %d entries", name, most)
		out = out[:most]
	}
	return out
}
