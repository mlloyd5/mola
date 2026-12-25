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
// find scripts, so it leaves out what > writes to, and looks into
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
		next    = wordCommand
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
		if target {
			target = false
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
				next = wordArg
			}
		case wordScript:
			switch {
			case codeOption.MatchString(w.text):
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
		}
		out = append(append(out, w), inside...)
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
		case c == ' ' || c == '\t' || c == '<':
			end()
		case c == '>':
			end()
			target = true
		case c == '&' && target: // >&2
		case strings.IndexByte(";|&()\n`", c) >= 0:
			end()
			next = wordCommand
		default:
			text.WriteByte(c)
			started = true
		}
	}
	end()
	if quote != 0 {
		// sh would not run this, so the quote is no quote: an apostrophe in a
		// here-document, say. It must not hide the scripts that come after it.
		out = append(out, shellWords(run[opened+1:], comments)...)
	}
	return out
}

// scriptsIn lists the project's own scripts that a hook's command runs,
// relative to the project directory. Files that it only reads or writes are
// left out: an agent may be there to change them. For a program that Mola
// doesn't know, as in xargs x.sh, an executable argument counts as a script.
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

// projectFile returns what an absolute path in a command names in the project
// directory, relative to it, or "". The path can start with a variable that
// has the same value in every hook. It needn't exist.
func (p *Project) projectFile(word string) string {
	if strings.HasPrefix(word, "~/") {
		word = "$HOME" + word[1:]
	}
	path := filepath.Clean(os.Expand(word, func(name string) string {
		switch name {
		case "MOLA_PROJECT":
			return p.Dir
		case "HOME":
			return os.Getenv(name)
		}
		return ""
	}))
	project, err := os.Stat(p.Dir)
	if err != nil || !filepath.IsAbs(path) {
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
