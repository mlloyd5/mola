package config

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	// interpreter runs the file that its first argument names.
	interpreter = regexp.MustCompile(`^(sh|bash|zsh|dash|ksh|python[0-9.]*|node|ruby|perl|php|go|deno|bun|uv|tsx)$`)
	// prefix comes before a command. The numbers are for timeout and nice.
	prefix = regexp.MustCompile(`^(if|then|else|elif|do|while|until|!|\{|exec|env|command|time|nohup|nice|npx|timeout|[0-9.]+[smh]?|-.*)$`)
	shell  = regexp.MustCompile(`^(sh|bash|zsh|dash|ksh)$`)
	// An interpreter's options that take the next word: code, or a value as in
	// bash -euo pipefail.
	codeOption  = regexp.MustCompile(`^-[a-z]*c$`)
	valueOption = regexp.MustCompile(`^-[a-z]*o$`)
	// The same for interpreters that aren't shells: perl -ne, node --eval.
	evalOption = regexp.MustCompile(`^(-[a-z]*e|--eval|--print)$`)

	// The start of a here-document: <<EOF, <<-EOF, << 'EOF'.
	hereDoc = regexp.MustCompile(`^<<(-?)[ \t]*(?:'([^'\n]+)'|"([^"\n]+)"|\\?([^\s<>;|&()'"\\]+))`)

	// What a command writes, or only looks at: the word after an option, its
	// last argument, or all of them. A script of the project can have one of
	// these names too, and mean something else.
	outputOption = regexp.MustCompile(`^(-o|--?out(put|file|-file)?)$`)
	writesLast   = regexp.MustCompile(`^((/usr)?/bin/)?(cp|mv|ln|install)$`)
	runsNoArg    = regexp.MustCompile(`^((/usr)?/bin/)?(tee|touch|rm|chmod|strip|test|\[)$`)
	number       = regexp.MustCompile(`^[0-9]+$`)
)

// word is a word of a shell command, without its quotes.
type word struct {
	text string
	runs bool // as a program with a path, or as an interpreter's script
}

// What the next word of a command is.
const (
	wordCommand = iota
	wordScript  // an interpreter's
	wordCode    // after sh -c
	wordValue   // of an interpreter's option
	wordArg
)

// shellWords splits a command into words, roughly as sh does. It is there to
// find scripts, so it leaves out files that the command writes, and looks into
// quotes that hold a command of their own. Text in quotes can hold a # that
// starts no comment, so the caller says whether there are any.
func shellWords(run string, comments bool) []word {
	var (
		out     []word
		text    strings.Builder
		quote   byte
		opened  int  // where the quote starts
		started bool // "" is a word too
		inShell bool // the interpreter is a shell, so its code is a command
		target  bool // the next word is where > writes to
		output  bool // the next word is where an option like -o writes to
		next    = wordCommand
		command string   // the program that the arguments are for
		last    = -1     // its last argument, in out
		docs    []string // here-documents that start on the next line
		skip    int      // up to where they end
	)
	end := func() {
		if !started {
			return
		}
		w := word{text: text.String()}
		text.Reset()
		started = false
		var inside []word
		if code := next == wordCode && inShell; code || strings.Contains(w.text, "$(") || strings.Contains(w.text, "`") {
			inside = shellWords(w.text, code)
		}
		if target || output {
			target, output = false, false
			out = append(out, inside...)
			return
		}
		switch next {
		case wordCommand:
			switch {
			case assignment.MatchString(w.text) || prefix.MatchString(w.text):
			case w.text == "." || w.text == "source" || interpreter.MatchString(filepath.Base(w.text)):
				w.runs = strings.Contains(w.text, "/")
				next, inShell = wordScript, shell.MatchString(filepath.Base(w.text))
			default:
				// Without a slash the shell looks in $PATH.
				w.runs = strings.Contains(w.text, "/")
				next, command = wordArg, w.text
			}
		case wordScript:
			switch {
			case codeOption.MatchString(w.text) || !inShell && evalOption.MatchString(w.text):
				next = wordCode
			case valueOption.MatchString(w.text):
				next = wordValue
			case strings.HasPrefix(w.text, "-") || w.text == "run" || interpreter.MatchString(w.text): // uv run python x.py
				inShell = inShell || shell.MatchString(w.text)
			default:
				w.runs, next = true, wordArg
			}
		case wordCode:
			next = wordArg
		case wordValue:
			next = wordScript
		case wordArg:
			if runsNoArg.MatchString(command) {
				out = append(out, inside...)
				return
			}
			// xargs -o takes no file, and a script can follow it.
			output = outputOption.MatchString(w.text) && filepath.Base(command) != "xargs"
			last = len(out)
		}
		out = append(append(out, w), inside...)
	}
	endCommand := func() {
		end()
		if last >= 0 && writesLast.MatchString(command) {
			out = slices.Delete(out, last, last+1)
		}
		next, command, last, output = wordCommand, "", -1, false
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
		case c == '<' && hereDoc.MatchString(run[i:]):
			end()
			m := hereDoc.FindStringSubmatch(run[i:])
			if doc, after, ok := hereText(run, max(skip, lineAfter(run, i)), m[2]+m[3]+m[4], m[1] != ""); ok {
				docs, skip = append(docs, doc), after
				i += len(m[0]) - 1
			}
		case c == ' ' || c == '\t' || c == '<':
			end()
		case c == '>':
			if number.MatchString(text.String()) { // 2>
				text.Reset()
				started = false
			}
			end()
			target = true
		case c == '&' && target: // >&2
		case strings.IndexByte(";|&()\n`", c) >= 0:
			endCommand()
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
	if quote != 0 {
		// sh would not run this, so the quote is no quote: an apostrophe in the
		// text of a here-document, say. It must not hide what comes after it.
		out = append(out, shellWords(run[opened+1:], comments)...)
	}
	return out
}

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

// scriptsIn lists the project's own scripts that a hook's command runs,
// relative to the project directory. Files that it only reads or writes are
// left out: an agent may be there to change them. An executable argument counts
// as a script, as in xargs x.sh, unless the command is known not to run it.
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

// unknownScript returns a path that a command runs, as written, if it is in
// the project but only the shell can tell which file it is. Otherwise "".
func (p *Project) unknownScript(run string) string {
	for _, w := range shellWords(run, true) {
		if _, ok := p.expand(w.text); !ok && w.runs && strings.Contains(w.text, "MOLA_PROJECT") {
			return w.text
		}
	}
	return ""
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
// directory, relative to it, or "" if that isn't one file. It needn't exist.
func (p *Project) projectFile(word string) string {
	path, ok := p.expand(word)
	project, err := os.Stat(p.Dir)
	if !ok || err != nil || !filepath.IsAbs(path) {
		return ""
	}
	// Compared as files, since a link can give the project another name.
	for dir := path; dir != filepath.Dir(dir); {
		dir = filepath.Dir(dir)
		if info, err := os.Stat(dir); err == nil && os.SameFile(project, info) {
			rel, _ := filepath.Rel(dir, path)
			return rel
		}
	}
	return ""
}
