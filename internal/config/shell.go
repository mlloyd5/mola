package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	// keyword comes before a command.
	keyword = regexp.MustCompile(`^(if|then|else|elif|do|while|until|!|\{)$`)

	// The start of a here-document: <<EOF, <<-EOF, << 'EOF'.
	hereDoc = regexp.MustCompile(`^<<(-?)[ \t]*(?:'([^'\n]+)'|"([^"\n]+)"|\\?([^\s<>;|&()'"\\]+))`)

	// What a command writes, or only looks at: the word after an option, its
	// last argument, or all of them. A script of the project can have one of
	// these names too, and mean something else.
	outputOption = regexp.MustCompile(`^(-o|--?out(put|file|-file)?)$`)
	writesLast   = regexp.MustCompile(`^((/usr)?/bin/)?(cp|mv|ln|install)$`)
	// Commands that print a name or a file, such as echo and cat, aren't here:
	// what they print can be a script for the next one.
	runsNoArg = regexp.MustCompile(`^((/usr)?/bin/)?(tee|touch|rm|chmod|strip|test|\[\[?|cd|mkdir|type|which` +
		`|grep|egrep|fgrep|rg|diff|cmp|comm|head|tail|wc|stat|file|du|sort|uniq|cut|md5|md5sum|sha1sum|sha256sum|shasum|cksum` +
		`|git|gofmt|goimports|gofumpt|staticcheck|shellcheck|shfmt|eslint|prettier|tsc|ruff|black|isort|flake8|pylint|mypy|pyright|rubocop` +
		`|json\.tool|py_compile|go (vet|fmt|build|install|list|mod|doc)|deno (fmt|lint|check|cache|info|doc|compile)|bun build)$`)
	number = regexp.MustCompile(`^[0-9]+$`)
	// ownProgram is a command that Mola compares itself.
	ownProgram = regexp.MustCompile(`^(\$\{?MOLA_PROJECT\b|[^/$~]+/)`)
	scriptName = regexp.MustCompile(`\.(sh|bash|zsh|ksh|fish|py|[cm]?[jt]s|[jt]sx|rb|pl|php|go|lua|awk|sed|jq|r|R|jl|exs|java|jar|swift|bats|mk|ps1|tcl)$`)
)

// word is a word of a shell command, without its quotes.
type word struct {
	text   string
	runs   bool // as a program with a path, an interpreter's script, or a file that its options load
	maybe  bool // the command may run it: Mola doesn't know that command, or an option
	place  bool // and it stands where the command or the script would
	module bool // the name of a module, as after python -m
	dir    bool // what follows may run there, as after cd or make -C

	loop string // the variable that takes it, as in for x in a b
	led  bool   // the text is what follow made of it
}

// What the next word of a command is.
const (
	wordCommand = iota
	wordScript  // an interpreter's
	wordCode    // after sh -c
	wordData    // not run
	wordValue   // of an option
	wordLoad    // a file that an option loads
	wordOpen    // the script, after an option
	wordModule  // or a command, after an option
	wordArg
)

// command is what shellWords knows about the command it is in.
type command struct {
	next    int
	name    string
	run     *runner // whose options come next
	pending []int   // what the words after its last option are
	ended   bool    // no more options
	left    int     // words before the command, as in timeout 60
	sub     bool    // after run in uv run
	checks  bool    // the script is only checked
	coded   bool    // -e gave the code, so the rest is data
	stdin   bool    // the script comes from there
	files   bool    // go run a.go b.go
	unsure  bool    // an unknown option, so what follows is a guess
	value   bool    // the last word was that option
	alone   bool    // the last word was one that probably takes no value
	loop    string  // the variable of a for
	filled  int     // the word that $( ) is the value of, in out from 1, and
	from    int     // where that starts
	xargs   bool    // its command gets more arguments
	find    *runner // goes on after -exec x ;
	output  bool    // the next word is where an option like -o writes to
	last    int     // the last argument, in out
	input   []int   // what < reads, in out
}

// shellWords splits a command into words, roughly as sh does. It is there to
// find scripts, so it leaves out files that the command writes or only reads,
// and looks into quotes that hold a command of their own. Text in quotes can
// hold a # that starts no comment, so the caller says whether there are any.
func shellWords(run string, comments bool) []word {
	var (
		out     []word
		text    strings.Builder
		quote   byte
		opened  int  // where the quote starts
		started bool // "" is a word too
		target  bool // the next word is where > writes to
		input   bool // the next word is what < reads
		cmd     = command{last: -1}
		outer   []command // that $( and <( interrupt
		docs    []string  // here-documents that start on the next line
		skip    int       // up to where they end
	)
	inner := func(s string, code bool) []word {
		switch {
		case code:
			return shellWords(s, true)
		case strings.Contains(s, "$(") || strings.Contains(s, "`"):
			return shellWords("test "+s, false) // only what is in the $( ) runs
		}
		return nil
	}
	start := func(w word) {
		// Without a / the shell looks in $PATH. A variable can have one.
		w.runs = strings.Contains(w.text, "/") || strings.HasPrefix(w.text, "$")
		if cmd.run != nil && cmd.run.files {
			w.runs = w.runs || scriptName.MatchString(w.text)
		}
		if cmd.unsure && !scriptName.MatchString(w.text) {
			w.runs, w.maybe, w.place = false, true, w.runs
		}
		was := cmd
		cmd = command{name: w.text, last: -1, xargs: was.xargs, find: was.find, unsure: was.unsure, input: was.input}
		if r := runnerFor(w.text); r != nil {
			cmd.run, cmd.next, cmd.left = r, r.what, r.operands
			cmd.xargs = cmd.xargs || r.xargs
			cmd.unsure = false
			if r.commands != "" && r.what == wordData {
				cmd.find = r
			}
		} else {
			cmd.next = wordArg
			cmd.unsure = cmd.unsure || !ownProgram.MatchString(w.text)
		}
		out = append(append(out, w), inner(w.text, false)...)
	}
	// take adds a word that an option takes.
	take := func(s string, kind int) {
		w := word{text: s}
		switch kind {
		case wordModule:
			if cmd.find != nil { // -exec leaves no doubt
				cmd.unsure = false
			}
			start(w)
			if cmd.find == nil {
				out[len(out)-1].module = true
			}
			return
		case wordCode:
			cmd.coded = true
			out = append(append(out, w), inner(s, cmd.run.shell)...)
			return
		case wordOpen:
			w.runs, cmd.next = !cmd.checks, wordArg
		case wordLoad:
			w.runs = true
		case wordValue:
			w.maybe, w.dir = true, true
		}
		out = append(append(out, w), inner(s, false)...)
	}
	option := func(s string) {
		r := cmd.run
		name, value, joined := strings.Cut(s, "=")
		if r.words {
			name = "-" + strings.TrimLeft(name, "-")
		}
		out = append(append(out, word{text: s}), inner(s, false)...)
		if kind, ok := r.option(name); ok || strings.HasPrefix(name, "--") || r.words {
			switch {
			case !ok:
				cmd.alone = !joined && standsAlone.MatchString(name)
				cmd.value = !joined && !cmd.alone
				cmd.unsure = cmd.unsure || cmd.value
			case kind == wordData:
				cmd.checks = true
			case joined:
				take(value, kind)
			case kind == wordCode && r.what == wordScript && r.shell:
				cmd.next = wordCode
			default:
				cmd.pending = append(cmd.pending, kind)
			}
			return
		}
		for i, c := range s[1:] {
			kind, ok := r.option("-" + string(c))
			rest := s[1:][i+len(string(c)):]
			switch {
			case strings.ContainsRune(r.attached, c):
				return
			case r.shell && r.what == wordScript: // sh takes nothing from the same word
				if c == 's' {
					cmd.stdin, cmd.next = true, wordArg
				} else if kind == wordCode {
					cmd.next = wordCode
				} else if kind == wordData {
					cmd.checks = true
				} else if ok {
					cmd.pending = append(cmd.pending, kind)
				}
			case !ok:
				cmd.alone = true
			case kind == wordData:
				cmd.checks = true
			case rest != "":
				take(rest, kind)
				return
			default:
				cmd.pending = append(cmd.pending, kind)
			}
		}
	}
	// operand handles a word that is no option of cmd.run, and reports whether
	// it was the command, the script or something before them.
	operand := func(w word) bool {
		r, value, alone := cmd.run, cmd.value, cmd.alone
		cmd.value, cmd.alone = false, false
		if r.subs != "" && !cmd.ended && slices.Contains(strings.Fields(r.subs), w.text) {
			cmd.sub = true
			out = append(out, w)
			return true
		}
		if r.subs != "" && !cmd.sub && !(r.direct && (cmd.coded || fileLike(w.text))) || r.named && cmd.sub && !cmd.coded && !fileLike(w.text) && !strings.HasPrefix(w.text, "$") && w.text != "-" {
			name := w.text
			if cmd.sub {
				name = "run"
			}
			cmd.name, cmd.run, cmd.next, cmd.unsure = filepath.Base(cmd.name)+" "+name, nil, wordArg, true
			out = append(out, w)
			return true
		}
		switch cmd.next {
		case wordCommand:
			if cmd.checks { // command -v
				return true
			}
			if cmd.left > 0 || w.text == "-" || assignment.MatchString(w.text) {
				if w.text != "-" && !assignment.MatchString(w.text) {
					cmd.left--
				}
				out = append(append(out, w), inner(w.text, false)...)
				return true
			}
			start(w)
			return true
		case wordCode:
			if r.what == wordScript {
				cmd.next = wordArg
			}
			out = append(append(out, w), inner(w.text, r.shell && !cmd.checks)...)
			return true
		case wordScript:
			switch {
			case cmd.coded || cmd.files && !strings.HasSuffix(w.text, ".go"):
				cmd.next = wordArg
				return false
			case cmd.checks:
				cmd.next = wordArg
				out = append(out, inner(w.text, false)...)
				return true
			case w.text == "-":
				cmd.stdin = true
			case value && !scriptName.MatchString(w.text): // the option's, or else the script
				w.maybe, w.place = true, true
				out = append(append(out, w), inner(w.text, false)...)
				return true
			case cmd.unsure && !value:
				w.maybe, w.place = true, true
			default:
				w.runs = true
				cmd.unsure = cmd.unsure || alone && !scriptName.MatchString(w.text)
			}
			cmd.next = wordArg
			if r.words && strings.HasSuffix(w.text, ".go") {
				cmd.next, cmd.files, cmd.ended = wordScript, true, true
			}
			out = append(append(out, w), inner(w.text, false)...)
			return true
		case wordData:
			if value && !r.words {
				w.maybe = true
				out = append(append(out, w), inner(w.text, false)...)
				return true
			}
		}
		return false
	}
	end := func() {
		if !started {
			return
		}
		w := word{text: text.String()}
		text.Reset()
		started = false
		switch {
		case target || cmd.output:
			target, cmd.output = false, false
			out = append(out, inner(w.text, false)...)
			return
		case input:
			input = false
			cmd.input = append(cmd.input, len(out))
			out = append(append(out, word{}), inner(w.text, false)...)
			out[cmd.input[len(cmd.input)-1]].text = w.text
			return
		case cmd.find != nil && (w.text == ";" || w.text == "+"):
			cmd = command{next: wordData, run: cmd.find, find: cmd.find, last: -1, input: cmd.input}
			return
		case cmd.run != nil && len(cmd.pending) > 0:
			kind := cmd.pending[0]
			cmd.pending = cmd.pending[1:]
			take(w.text, kind)
			return
		case cmd.run != nil && cmd.next != wordArg && !cmd.ended && w.text == "--":
			cmd.ended = true
			return
		case cmd.run != nil && cmd.next != wordArg && !cmd.ended && len(w.text) > 1 &&
			(w.text[0] == '-' || w.text[0] == '+' && cmd.run.shell && cmd.run.what == wordScript):
			option("-" + w.text[1:])
			return
		case cmd.run != nil && cmd.next != wordArg && operand(w):
			return
		case cmd.run == nil && cmd.next == wordCommand:
			if assignment.MatchString(w.text) || keyword.MatchString(w.text) {
				out = append(append(out, w), inner(w.text, false)...)
			} else {
				start(w)
			}
			return
		}
		if cmd.name == "cd" || cmd.name == "pushd" {
			w.dir = true
			out = append(append(out, w), inner(w.text, false)...)
			return
		}
		if cmd.next == wordData && !assignment.MatchString(w.text) || runsNoArg.MatchString(cmd.name) {
			out = append(out, inner(w.text, false)...)
			return
		}
		cmd.output = outputOption.MatchString(w.text)
		w.maybe = cmd.unsure
		if w.text != "in" {
			w.loop = cmd.loop
		}
		if cmd.name == "for" && cmd.loop == "" {
			cmd.loop = w.text
		}
		cmd.last = len(out)
		out = append(append(out, w), inner(w.text, false)...)
	}
	endCommand := func() {
		end()
		scripted := cmd.run != nil && cmd.run.what == wordScript && (cmd.run.subs == "" || cmd.run.direct)
		fromInput := scripted && !cmd.checks && !cmd.coded && (cmd.stdin || cmd.next == wordScript && !cmd.files)
		for _, i := range cmd.input {
			switch {
			case !fromInput:
				out[i].text = "" // only read
			case cmd.unsure:
				out[i].maybe, out[i].place = true, true
			default:
				out[i].runs = true
			}
		}
		if cmd.xargs && fromInput && cmd.input == nil {
			out = append(out, word{text: "{}", runs: true})
		}
		if cmd.last >= 0 && writesLast.MatchString(cmd.name) {
			out[cmd.last].text = ""
		}
		cmd = command{last: -1}
		target, input = false, false
	}
	for i := 0; i < len(run); i++ {
		c := run[i]
		switch {
		case c == '\\' && quote != '\'' && i+1 < len(run):
			if i++; run[i] != '\n' { // else the line goes on
				text.WriteByte(run[i])
				started = true
			}
		case c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote, opened, started = c, i, true
		case quote != 0:
			text.WriteByte(c)
		case c == '#' && comments && !started:
			for i+1 < len(run) && run[i+1] != '\n' {
				i++
			}
		case c == '<' && strings.HasPrefix(run[i:], "<<<"):
			end()
			i += 2
			input = true
		case c == '<' && hereDoc.MatchString(run[i:]):
			end()
			m := hereDoc.FindStringSubmatch(run[i:])
			if doc, after, ok := hereText(run, max(skip, lineAfter(run, i)), m[2]+m[3]+m[4], m[1] != ""); ok {
				docs, skip = append(docs, doc), after
				i += len(m[0]) - 1
			}
		case c == ' ' || c == '\t':
			end()
		case c == '<':
			end()
			input = true
		case c == '>':
			if number.MatchString(text.String()) { // 2>
				text.Reset()
				started = false
			}
			end()
			target = true
		case c == '&' && target: // >&2
		case c == '(' && i > 0 && strings.IndexByte("$<>", run[i-1]) >= 0:
			end()
			target, input = false, false
			cmd.filled, cmd.from = 0, i
			if n := len(out); run[i-1] == '$' && n > 0 && assignment.FindString(out[n-1].text)+"$" == out[n-1].text {
				cmd.filled = n
			}
			outer = append(outer, cmd)
			cmd = command{last: -1}
		case c == ')' && len(outer) > 0:
			endCommand()
			cmd, outer = outer[len(outer)-1], outer[:len(outer)-1]
			if cmd.filled > 0 {
				out[cmd.filled-1].text += run[cmd.from : i+1]
				cmd.filled = 0
			}
		case strings.IndexByte(";|&()\n`", c) >= 0:
			endCommand()
			if c == '(' && len(outer) > 0 { // $((1<<2)), or a subshell in $( )
				outer = append(outer, cmd)
			}
			if c == '\n' && docs != nil {
				// Read on its own, so that an apostrophe in it opens no quote.
				for _, doc := range docs {
					out = append(out, shellWords(doc, comments)...)
				}
				docs, i = nil, skip-1
			}
		default:
			text.WriteByte(c)
			started = true
		}
	}
	endCommand()
	for len(outer) > 0 {
		cmd, outer = outer[len(outer)-1], outer[:len(outer)-1]
		endCommand()
	}
	if quote != 0 {
		// sh would not run this, so the quote is no quote: an apostrophe in the
		// text of a here-document, say. It must not hide what comes after it.
		out = append(out, shellWords(run[opened+1:], comments)...)
	}
	return slices.DeleteFunc(out, func(w word) bool { return w.text == "" })
}

// fileLike reports whether a word looks like the name of a script.
func fileLike(s string) bool { return strings.Contains(s, "/") || scriptName.MatchString(s) }

// lineAfter is where the line after the one at i starts.
func lineAfter(run string, i int) int {
	line, _, _ := strings.Cut(run[i:], "\n")
	return min(i+len(line)+1, len(run))
}

// hereText returns the here-document at start, which ends at a line with only
// the word end, and where the command goes on after it. ok is false if no line
// ends it, as in $((1<<2)).
func hereText(run string, start int, end string, tabs bool) (doc string, after int, ok bool) {
	for at := start; at < len(run); {
		line, _, _ := strings.Cut(run[at:], "\n")
		next := lineAfter(run, at)
		if line == end || tabs && strings.TrimLeft(line, "\t") == end {
			return run[start:at], next, true
		}
		at = next
	}
	return "", 0, false
}

// scriptsIn lists the project's own scripts that a hook's command runs, and the
// files that an interpreter's options load, relative to the project directory.
// Files that it only reads or writes are left out: an agent may be there to
// change them. An executable argument counts as a script, as in ./all.sh x.sh,
// unless the command is known not to run it.
func (p *Project) scriptsIn(run string) []string {
	var out []string
	add := func(path string) {
		if path != "" && !slices.Contains(out, path) {
			out = append(out, path)
		}
	}
	if path, _, err := hookScript(run); err == nil {
		add(path)
	}
	for _, w := range shellWords(run, true) {
		path := p.projectFile(w.text)
		if path == "" {
			continue
		}
		info, err := os.Stat(filepath.Join(p.Dir, path))
		if w.runs && (err != nil || info.Mode().IsRegular()) || err == nil && executable(info) {
			add(path)
		}
	}
	return out
}

func executable(info os.FileInfo) bool {
	return info.Mode().IsRegular() && info.Mode()&0o111 != 0
}

// variable is one in a word: $x, ${x} or ${x%/}.
var variable = regexp.MustCompile(`\$(\w+)|\$\{(\w+)[^}]*\}`)

// fill replaces variables by their values, one result for each value.
func fill(text string, vars map[string][]string) []string {
	var out []string
	for i, more := 0, true; more && i < 16; i++ {
		more = false
		s := variable.ReplaceAllStringFunc(text, func(v string) string {
			m := variable.FindStringSubmatch(v)
			values := vars[m[1]+m[2]]
			if len(values) == 0 {
				return v
			}
			more = more || i+1 < len(values)
			return values[min(i, len(values)-1)]
		})
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// relative reports whether a word can be a path from the current directory.
func relative(text string) bool {
	return filepath.IsLocal(text) && !strings.HasPrefix(text, "$") && !strings.HasPrefix(text, "~") && !assignment.MatchString(text)
}

// follow returns the words of a command with the paths that they lead to by way
// of a variable that the command sets, or a cd. It is good enough for a warning
// but not to compare files: which value or directory counts is a guess.
func (p *Project) follow(run string) []word {
	var out []word
	vars := map[string][]string{}
	dirs := []string{"."} // where relative paths can start, the likeliest last
	// find looks for a path in those.
	find := func(text string, there func(path string) bool) (string, bool) {
		for _, dir := range slices.Backward(dirs) {
			path := filepath.Clean(dir + "/" + text)
			if _, known := p.expand(dir); !known || there(p.locate(path)) {
				return path, true
			}
		}
		return text, false
	}
	for _, w := range shellWords(run, true) {
		for _, text := range fill(w.text, vars) {
			w := w
			w.led, w.text = text != w.text, text
			switch {
			case w.module:
				_, w.module = find(strings.ReplaceAll(text, ".", "/"), func(path string) bool { return isDir(path) || isFile(path+".py") })
			case relative(text):
				path, ok := find(text, func(path string) bool { return isDir(path) || isFile(path) })
				if _, known := p.expand(path); ok && (known || w.runs || w.place) && !relative(path) {
					w.led, w.text = true, path
				} else if ok && known {
					w.text = path
				}
			}
			name, value, set := strings.Cut(text, "=")
			if set = set && assignment.MatchString(text); w.loop != "" {
				name, value, set = w.loop, text, true
			}
			if set && !p.namesScript(value) { // that has a warning of its own
				vars[name] = append(vars[name], value)
			}
			if _, known := p.expand(w.text); w.dir && (isDir(p.locate(w.text)) || !known && inProject.MatchString(w.text)) {
				dirs = append(dirs, w.text)
			}
			out = append(out, w)
		}
	}
	return out
}

// inProject is a path in the project that needn't be known.
var inProject = regexp.MustCompile(`^(\$\{?MOLA_PROJECT\b|\$\(.*MOLA_PROJECT\b)`)

// script reports whether a word names a script of the project.
func (p *Project) script(text string) bool {
	if _, ok := p.expand(text); !ok {
		return strings.Contains(text, "MOLA_PROJECT") && scriptName.MatchString(text)
	}
	path := p.projectFile(text)
	return path != "" && isScript(filepath.Join(p.Dir, path))
}

// namesScript also finds one among other words, as in the value of a variable.
func (p *Project) namesScript(text string) bool {
	return slices.ContainsFunc(append(strings.Fields(text), text), p.script)
}

// unsureScripts says what a command runs, or may run, from the project while
// scriptsIn can't tell which file it is.
func (p *Project) unsureScripts(run string) []string {
	var out []string
	add := func(format, name string) {
		if s := fmt.Sprintf(format, name); !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	project := strings.Contains(run, "MOLA_PROJECT")
	for _, w := range p.follow(run) {
		_, known := p.expand(w.text)
		path := p.projectFile(w.text)
		file := filepath.Join(p.Dir, path)
		name, value, _ := strings.Cut(w.text, "=")
		switch {
		case w.module:
			add("which files the module %s is made of", w.text)
		case w.runs && project && w.text == "{}":
			add("%s", "which scripts this runs")
		case (w.runs || w.place) && !known && (inProject.MatchString(w.text) || !w.led && strings.Contains(w.text, "MOLA_PROJECT")):
			add("which script %s is", w.text)
		case (w.runs || w.place) && path != "" && isDir(file):
			add("which files in %s this runs", w.text)
		case !w.led && p.compared(w.text):
		case w.led && path != "" && (w.runs || p.compared(w.text)),
			w.place && path != "" && isFile(file), w.maybe && p.script(w.text):
			add("whether %s is a script that this runs", w.text)
		case assignment.MatchString(w.text):
			if p.namesScript(value) {
				add("whether this runs the script in $%s", name)
			}
			for _, dir := range filepath.SplitList(value) {
				if name == "PATH" && p.projectFile(dir) != "" && isDir(p.locate(dir)) {
					add("which programs this runs from %s", dir)
				}
			}
		}
	}
	return out
}

// compared reports whether an argument is on the list for being executable.
func (p *Project) compared(text string) bool {
	path := p.projectFile(text)
	info, err := os.Stat(filepath.Join(p.Dir, path))
	return path != "" && err == nil && executable(info)
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// isScript reports whether a file is one, by its name or its first line.
func isScript(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if scriptName.MatchString(path) || executable(info) {
		return true
	}
	b, err := os.ReadFile(path)
	return err == nil && strings.HasPrefix(string(b), "#!")
}

// expand fills in the variables of a path that have the same value in every
// hook. ok is false if the path depends on anything else.
func (p *Project) expand(word string) (path string, ok bool) {
	if strings.HasPrefix(word, "~/") {
		word = "$HOME" + word[1:]
	}
	// shellWords ends an unquoted word at the ( of $(.
	ok = !strings.Contains(word, "$(") && !strings.HasSuffix(word, "$")
	path = filepath.Clean(os.Expand(word, func(name string) string {
		switch name {
		case "MOLA_PROJECT":
			return p.Dir
		case "HOME":
			return os.Getenv(name)
		}
		ok = false
		return ""
	}))
	if ok && strings.ContainsAny(word, "*?[`") {
		// In quotes these can be part of a name.
		_, err := os.Stat(path)
		ok = err == nil
	}
	return path, ok
}

// projectFile returns what an absolute path in a command names in the project
// directory, relative to it, or "" if that isn't one path in it. It needn't exist.
func (p *Project) projectFile(word string) string {
	path, ok := p.expand(word)
	project, err := os.Stat(p.Dir)
	if !ok || err != nil || !filepath.IsAbs(path) {
		return ""
	}
	// Compared as files, since a link can give the project another name.
	for dir := path; ; dir = filepath.Dir(dir) {
		if info, err := os.Stat(dir); err == nil && os.SameFile(project, info) {
			rel, _ := filepath.Rel(dir, path)
			return rel
		}
		if dir == filepath.Dir(dir) {
			return ""
		}
	}
}

// locate returns where to look for a path of a command in the project
// directory, also for one from the workdir, or "".
func (p *Project) locate(text string) string {
	if path := p.projectFile(text); path != "" {
		return filepath.Join(p.Dir, path)
	}
	if relative(text) {
		return filepath.Join(p.Dir, text)
	}
	return ""
}
