package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"gopkg.in/yaml.v3"

	"github.com/mlloyd5/mola/internal/config"
)

// The documentation is read on github.com and as a site that GitHub Pages
// builds from docs/. Nothing here builds that site: these are the rules that
// keep a page working in both places, and true of the code.
func TestDocs(t *testing.T) {
	for _, problem := range docProblems(t, os.DirFS("../..")) {
		t.Error(problem)
	}
}

// Every check has to find the mistake that it is for. Each case makes one in
// the real documentation.
func TestDocsProblemsAreFound(t *testing.T) {
	const repo = "https://github.com/mlloyd5/mola/"
	for _, c := range []struct{ name, file, old, new, want string }{
		{"page that doesn't exist", "docs/plans.md", "\n## ", "\n[x](nowhere.md)\n\n## ", "docs/plans.md: nowhere.md leads nowhere"},
		{"name in another case", "docs/plans.md", "\n## ", "\n[x](Tickets.md)\n\n## ", "docs/plans.md: Tickets.md leads nowhere"},
		{"anchor on another page", "docs/plans.md", "\n## ", "\n[x](tickets.md#nothing)\n\n## ", "docs/plans.md: tickets.md#nothing leads nowhere"},
		{"anchor on the same page", "docs/plans.md", "\n## ", "\n[x](#nothing)\n\n## ", "docs/plans.md: #nothing leads nowhere"},
		{"link by reference", "docs/plans.md", "\n## ", "\n[x]: nowhere.md\n\n## ", "docs/plans.md: nowhere.md leads nowhere"},
		{"README", "README.md", "\n## ", "\n[x](docs/nowhere.md)\n\n## ", "README.md: docs/nowhere.md leads nowhere"},
		{"anchor in README", "README.md", "\n## ", "\n[x](docs/plans.md#nothing)\n\n## ", "README.md: docs/plans.md#nothing leads nowhere"},
		{"README of an example", "examples/plans/README.md", "\n## ", "\n[x](../nowhere)\n\n## ", "examples/plans/README.md: ../nowhere leads nowhere"},
		{"file on github.com", "docs/plans.md", "\n## ", "\n[x](" + repo + "blob/main/nowhere.go)\n\n## ", "docs/plans.md: " + repo + "blob/main/nowhere.go leads nowhere"},
		{"directory as a file", "docs/plans.md", "\n## ", "\n[x](" + repo + "blob/main/examples)\n\n## ", "docs/plans.md: " + repo + "blob/main/examples leads nowhere"},
		{"link out of docs", "docs/plans.md", "\n## ", "\n[x](../PLAN.md)\n\n## ", "docs/plans.md: ../PLAN.md isn't a page of the site"},
		{"link to a file that isn't a page", "docs/plans.md", "\n## ", "\n[x](skills/mola-tickets/SKILL.md)\n\n## ", "docs/plans.md: skills/mola-tickets/SKILL.md isn't a page of the site"},
		{"link text on two lines", "docs/plans.md", "\n## ", "\n[two\nlines](tickets.md)\n\n## ", "docs/plans.md: the text of the link to tickets.md is on two lines"},
		{"braces", "docs/guides.md", "\n## ", "\n`{{ .Event.task }}`\n\n## ", "docs/guides.md: {{ outside a raw block"},
		{"tag", "docs/guides.md", "\n## ", "\n`{% if x %}`\n\n## ", "docs/guides.md: {% outside a raw block"},
		{"raw that isn't closed", "docs/guides.md", "\n## ", "\n<!-- {% raw %} -->\n\n## ", "docs/guides.md: a raw block isn't closed"},
		{"comment behind a command", "docs/plans.md", "mola plan new csv-export\n", "mola plan new csv-export  # a template\n", "docs/plans.md: a comment in commands to paste: mola plan new csv-export  # a template"},
		{"no front matter", "docs/plans.md", "---\ntitle", "title", "docs/plans.md: no front matter with a title"},
		{"no title", "docs/plans.md", "title: Plans", "layout: default", "docs/plans.md: no front matter with a title"},
		{"title used twice", "docs/plans.md", "title: Plans", "title: Reference", `docs/reference.md: the title "Reference" is also that of docs/plans.md`},
		{"unknown parent", "docs/plans.md", "parent: Guides", "parent: Guide", `docs/plans.md: no page has the title of its parent "Guide"`},
		{"command", "docs/cli.md", "### mola reconcile", "### reconcile", "docs/cli.md: no heading for mola reconcile"},
		{"command in the code", "cmd/mola/main.go", `case "reconcile":`, `case "reconcile", "polish":`, "docs/cli.md: no heading for mola polish"},
		{"key of mola.yaml", "docs/configuration.md", "| `env_pass` |", "| env_pass |", "docs/configuration.md: no env_pass, which Policy accepts"},
		{"part of mola.yaml", "docs/configuration.md", "## prices", "## cost", "docs/configuration.md: no prices, which projectFile accepts"},
		{"key of a flow", "docs/flow-reference.md", "| `patience` |", "| patience |", "docs/flow-reference.md: no patience, which Step accepts"},
		{"key in the code", "internal/config/log.go", "type Log struct {", "type Log struct {\n\tLevel string `yaml:\"level\"`", "docs/configuration.md: no level, which Log accepts"},
		{"new type in the code", "internal/config/log.go", "type Log struct {", "type Other struct {\n\tLevel string `yaml:\"level\"`\n}\n\ntype Log struct {", "internal/config: the type Other isn't in configDocs"},
		{"unknown key in an example", "docs/index.md", "    model: ", "    modell: ", "docs/index.md: the project with mola.yaml and flows/change.yaml doesn't load"},
		{"example that needs another file", "README.md", "agent: builder", "agent: painter", "README.md: the project with mola.yaml and flows/change.yaml doesn't load"},
		{"template with a mistake", "docs/flow-reference.md", "{{ len .Steps.draft.Output }}", "{{ len .Steps.first.Output }}", "docs/flow-reference.md: mola validate finds a mistake in the project with flows/slogan.yaml and mola.yaml"},
		{"mark without a block", "README.md", "<!-- file: mola.yaml -->", "<!-- file: mola.yaml -->\n\ntext", "README.md: no block of code after the mark of mola.yaml"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b, err := os.ReadFile(filepath.Join("../..", c.file))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(b), c.old) {
				t.Fatalf("%s has no %q to change", c.file, c.old)
			}
			site := editedFS{os.DirFS("../.."), c.file, strings.Replace(string(b), c.old, c.new, 1)}
			problems := docProblems(t, site)
			if !slices.ContainsFunc(problems, func(p string) bool { return strings.HasPrefix(p, c.want) }) {
				t.Errorf("not found: %s\nonly %q", c.want, problems)
			}
		})
	}
}

// editedFS is a file system with other text in one of its files.
type editedFS struct {
	fs.FS
	name, text string
}

func (e editedFS) Open(name string) (fs.File, error) {
	if name == e.name {
		return fstest.MapFS{name: {Data: []byte(e.text)}}.Open(name)
	}
	return e.FS.Open(name)
}

func docProblems(t *testing.T, repo fs.FS) []string {
	t.Helper()
	d := &docs{repo: repo, pages: map[string]bool{}, texts: map[string]string{}}
	if err := d.read(); err != nil {
		t.Fatal(err)
	}
	d.links()
	d.liquid()
	d.comments()
	d.titles()
	if err := d.commands(); err != nil {
		t.Fatal(err)
	}
	if err := d.keys(); err != nil {
		t.Fatal(err)
	}
	d.projects(t)
	return d.problems
}

type docs struct {
	repo     fs.FS
	names    []string        // all files with documentation, sorted
	pages    map[string]bool // those that the site has
	texts    map[string]string
	problems []string
}

func (d *docs) problem(name, format string, args ...any) {
	d.problems = append(d.problems, name+": "+fmt.Sprintf(format, args...))
}

func (d *docs) read() error {
	b, err := fs.ReadFile(d.repo, "docs/_config.yml")
	if err != nil {
		return err
	}
	var site struct{ Exclude []string }
	if err := yaml.Unmarshal(b, &site); err != nil {
		return err
	}
	for _, pattern := range []string{"*.md", "examples/*/README.md", "docs/*.md", "docs/*/*.md", "docs/*/*/*.md"} {
		names, err := fs.Glob(d.repo, pattern)
		if err != nil {
			return err
		}
		for _, name := range names {
			b, err := fs.ReadFile(d.repo, name)
			if err != nil {
				return err
			}
			d.names = append(d.names, name)
			d.texts[name] = string(b)
			page, ok := strings.CutPrefix(name, "docs/")
			d.pages[name] = ok && !slices.ContainsFunc(site.Exclude, func(x string) bool {
				return page == x || strings.HasPrefix(page, strings.TrimSuffix(x, "/")+"/")
			})
		}
	}
	slices.Sort(d.names)
	return nil
}

var (
	fence      = regexp.MustCompile("(?ms)^( *)(````*)[^`\n]*\n.*?^ *````*$")
	inlineCode = regexp.MustCompile("(?s)``.+?``|`[^`]+`")
	inlineLink = regexp.MustCompile(`(?s)\[((?:[^\[\]]|\[[^\[\]]*\])*)\]\(([^)\s]+)[^)]*\)`)
	namedLink  = regexp.MustCompile(`(?m)^ *\[[^\]\n]+\]: *(\S+)`)
	heading    = regexp.MustCompile(`(?m)^#{1,6} +(.*?)[ #]*$`)
	notInSlug  = regexp.MustCompile(`[^\p{L}\p{N}_\- ]`)
	onGitHub   = regexp.MustCompile(`^https://github\.com/mlloyd5/mola/(blob|tree)/main/(.*)$`)
)

// prose is a text without its blocks of code. Lines stay where they are.
func prose(text string) string {
	return fence.ReplaceAllStringFunc(text, func(s string) string { return strings.Repeat("\n", strings.Count(s, "\n")) })
}

// anchors are what a link to a heading ends in. GitHub and the site make them
// in the same way.
func anchors(text string) map[string]bool {
	found := map[string]bool{}
	times := map[string]int{}
	for _, m := range heading.FindAllStringSubmatch(prose(text), -1) {
		title := inlineLink.ReplaceAllString(m[1], "$1")
		slug := strings.ReplaceAll(notInSlug.ReplaceAllString(strings.ToLower(title), ""), " ", "-")
		n := times[slug]
		times[slug]++
		if n > 0 {
			slug += "-" + strconv.Itoa(n)
		}
		found[slug] = true
	}
	return found
}

// stat finds a file only by its exact name, also on a disk that ignores case.
func (d *docs) stat(name string) (dir, ok bool) {
	if name == "." {
		return true, true
	}
	if parent, ok := d.stat(path.Dir(name)); !ok || !parent {
		return false, false
	}
	entries, err := fs.ReadDir(d.repo, path.Dir(name))
	if err != nil {
		return false, false
	}
	for _, e := range entries {
		if e.Name() == path.Base(name) {
			return e.IsDir(), true
		}
	}
	return false, false
}

func (d *docs) links() {
	for _, name := range d.names {
		// The text of a link may be code. Code with brackets in it isn't a link.
		text := inlineCode.ReplaceAllStringFunc(prose(d.texts[name]), func(s string) string {
			return strings.Repeat("x", strings.Count(s, "")) + strings.Repeat("\n", strings.Count(s, "\n"))
		})
		var targets []string
		for _, m := range inlineLink.FindAllStringSubmatch(text, -1) {
			targets = append(targets, m[2])
			if d.pages[name] && strings.Contains(m[1], "\n") {
				d.problem(name, "the text of the link to %s is on two lines, and the site doesn't change such links", m[2])
			}
		}
		for _, m := range namedLink.FindAllStringSubmatch(text, -1) {
			targets = append(targets, m[1])
		}
		for _, target := range targets {
			d.link(name, target)
		}
	}
}

func (d *docs) link(name, target string) {
	file, anchor, hasAnchor := strings.Cut(target, "#")
	kind := ""
	if m := onGitHub.FindStringSubmatch(file); m != nil {
		kind, file = m[1], path.Clean(m[2])
	} else if strings.Contains(target, ":") {
		return // another site
	} else if file == "" {
		file = name
	} else {
		file = path.Join(path.Dir(name), file)
		if d.pages[name] && !d.pages[file] && (strings.Contains(target, "/") || !strings.HasSuffix(file, ".md")) {
			d.problem(name, "%s isn't a page of the site; use its address on github.com", target)
			return
		}
	}
	dir, ok := d.stat(file)
	if ok && kind != "" {
		ok = dir == (kind == "tree")
	}
	if ok && hasAnchor && strings.HasSuffix(file, ".md") {
		b, err := fs.ReadFile(d.repo, file)
		ok = err == nil && anchors(string(b))[anchor]
	}
	if !ok {
		d.problem(name, "%s leads nowhere", target)
	}
}

var liquid = regexp.MustCompile(`\{%-? *(raw|endraw) *-?%\}|\{\{|\{%`)

// The site runs templates of its own over each page, and would silently leave
// out what looks like one.
func (d *docs) liquid() {
	for _, name := range d.names {
		if !d.pages[name] {
			continue
		}
		raw := false
		for _, m := range liquid.FindAllStringSubmatch(d.texts[name], -1) {
			switch {
			case !raw && m[1] == "raw":
				raw = true
			case raw && m[1] == "endraw":
				raw = false
			case !raw:
				d.problem(name, "%s outside a raw block", m[0])
			}
		}
		if raw {
			d.problem(name, "a raw block isn't closed")
		}
	}
}

var (
	commandBlock = regexp.MustCompile("(?ms)^ *```bash\n(.*?)^ *```$")
	shellComment = regexp.MustCompile(`(?m)^(?:.*\s)?#.*$`)
)

// comments looks at the commands that people paste. By default zsh, the shell
// of macOS, takes a comment at its prompt for arguments. Scripts are `sh`.
func (d *docs) comments() {
	for _, name := range d.names {
		if strings.HasPrefix(name, "docs/") && !d.pages[name] {
			continue
		}
		for _, block := range commandBlock.FindAllStringSubmatch(d.texts[name], -1) {
			for _, line := range shellComment.FindAllString(block[1], -1) {
				d.problem(name, "a comment in commands to paste: %s", strings.TrimSpace(line))
			}
		}
	}
}

func (d *docs) titles() {
	type front struct{ Title, Parent string }
	fronts, titles := map[string]front{}, map[string]string{}
	for _, name := range d.names {
		if !d.pages[name] {
			continue
		}
		var f front
		start, ok := strings.CutPrefix(d.texts[name], "---\n")
		start, _, closed := strings.Cut(start, "\n---\n")
		if !ok || !closed || yaml.Unmarshal([]byte(start), &f) != nil || f.Title == "" {
			d.problem(name, "no front matter with a title")
			continue
		}
		if first := titles[f.Title]; first != "" {
			d.problem(name, "the title %q is also that of %s", f.Title, first)
			continue
		}
		fronts[name], titles[f.Title] = f, name
	}
	for name, f := range fronts {
		if f.Parent != "" && titles[f.Parent] == "" {
			d.problem(name, "no page has the title of its parent %q", f.Parent)
		}
	}
}

// commands looks for a heading for each command that run compares cmd with.
func (d *docs) commands() error {
	b, err := fs.ReadFile(d.repo, "cmd/mola/main.go")
	if err != nil {
		return err
	}
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", b, 0)
	if err != nil {
		return err
	}
	found := map[string]bool{}
	add := func(exprs ...ast.Expr) {
		for _, e := range exprs {
			if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				s, _ := strconv.Unquote(lit.Value)
				found[s] = true
			}
		}
	}
	isCmd := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return ok && id.Name == "cmd"
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BinaryExpr:
			if isCmd(n.X) {
				add(n.Y)
			}
		case *ast.SwitchStmt:
			if n.Tag != nil && isCmd(n.Tag) {
				for _, s := range n.Body.List {
					add(s.(*ast.CaseClause).List...)
				}
			}
		case *ast.IndexExpr: // the commands that have a help text of their own
			if m, ok := n.X.(*ast.CompositeLit); ok && isCmd(n.Index) {
				for _, e := range m.Elts {
					add(e.(*ast.KeyValueExpr).Key)
				}
			}
		}
		return true
	})
	for _, want := range []string{"run", "validate", "ticket"} { // one from each place
		if !found[want] {
			return fmt.Errorf("the commands in main.go look different now: no %s in %v", want, found)
		}
	}
	delete(found, "help")
	delete(found, "-h")
	sections := anchors(d.texts["docs/cli.md"])
	for cmd := range found {
		if !sections["mola-"+cmd] {
			d.problem("docs/cli.md", "no heading for mola %s", cmd)
		}
	}
	return nil
}

// configDocs says where the reference has the keys of each type that YAML is
// read into: a page and one or more of its headings.
var configDocs = map[string][]string{
	"Settings":      {"configuration", "settings"},
	"OwnerSettings": {"settings", "Keys"},
	"Autonomy":      {"settings", "Keys"},
	"Approve":       {"settings", "Keys"},
	"Log":           {"configuration", "settings"},
	"Agent":         {"configuration", "agents", "Pools"},
	"Policy":        {"configuration", "agents"},
	"AgentLimits":   {"configuration", "agents"},
	"HarnessDef":    {"configuration", "harnesses"},
	"Repo":          {"configuration", "repos"},
	"Price":         {"configuration", "prices"},
	"Check":         {"configuration", "checks"},
	"ProjectHook":   {"configuration", "hooks"},
	"HookMatch":     {"configuration", "hooks"},
	"Tickets":       {"configuration", "tickets"},
	"Council":       {"configuration", "tickets"},
	"Route":         {"configuration", "routes"},
	"Match":         {"configuration", "routes"},
	"projectFile":   {"configuration"}, // each key has a heading
	"flowFile":      {"flow-reference", "The flow"},
	"Flow":          {"flow-reference", "The flow"},
	"Trigger":       {"flow-reference", "trigger"},
	"Limits":        {"flow-reference", "limits"},
	"Step":          {"flow-reference", "Keys of every step", "Prompt steps", "Shell steps", "Gate steps", "Score steps"},
	"StepHooks":     {"flow-reference", "Prompt steps"},
	"Hook":          {"flow-reference", "before and after"},
	"Parallel":      {"flow-reference", "Parallel steps", "Keys for experiments"},
	"Branch":        {"flow-reference", "Parallel steps"},
	"Accept":        {"flow-reference", "Accept steps"},
	// Nobody writes these by hand.
	"written":     nil, // parts of mola.yaml, read again
	"ProjectRef":  nil, // the list of mola projects
	"projectList": nil,
}

func (d *docs) keys() error {
	files, err := fs.Glob(d.repo, "internal/config/*.go")
	if err != nil {
		return err
	}
	types := map[string][]string{} // the keys of each type, those of nested ones included
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		b, err := fs.ReadFile(d.repo, name)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, b, 0)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			spec, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			ast.Inspect(spec.Type, func(n ast.Node) bool {
				if f, ok := n.(*ast.Field); ok && f.Tag != nil {
					tag, _ := strconv.Unquote(f.Tag.Value)
					key, _, _ := strings.Cut(reflect.StructTag(tag).Get("yaml"), ",")
					if key != "" && key != "-" {
						types[spec.Name.Name] = append(types[spec.Name.Name], key)
					}
				}
				return true
			})
			return false
		})
	}
	for name, keys := range types {
		where, ok := configDocs[name]
		if !ok {
			d.problem("internal/config", "the type %s isn't in configDocs, which says where its keys are documented", name)
			continue
		}
		if where == nil {
			continue
		}
		page := "docs/" + where[0] + ".md"
		documented := map[string]bool{}
		for _, title := range where[1:] {
			section, ok := d.section(page, title)
			if !ok {
				d.problem(page, "no heading %q, where the keys of %s should be", title, name)
			}
			for key := range tableKeys(section) {
				documented[key] = true
			}
		}
		if len(where) == 1 {
			for _, m := range heading.FindAllStringSubmatch(prose(d.texts[page]), -1) {
				documented[m[1]] = true
			}
		}
		for _, key := range keys {
			if !documented[key] {
				d.problem(page, "no %s, which %s accepts", key, name)
			}
		}
	}
	return nil
}

// section is the text from a heading to the next one of any level.
func (d *docs) section(page, title string) (string, bool) {
	text := prose(d.texts[page])
	all := heading.FindAllStringSubmatchIndex(text, -1)
	for i, m := range all {
		if text[m[2]:m[3]] == title {
			end := len(text)
			if i+1 < len(all) {
				end = all[i+1][0]
			}
			return text[m[1]:end], true
		}
	}
	return "", false
}

// tableKeys are the keys in the first column of a section's tables. One such
// as `limits.usd` counts for both of its parts.
func tableKeys(section string) map[string]bool {
	keys := map[string]bool{}
	for line := range strings.Lines(section) {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cell, _, _ := strings.Cut(line[1:], "|")
		for _, code := range inlineCode.FindAllString(cell, -1) {
			for key := range strings.SplitSeq(strings.Trim(code, "`"), ".") {
				keys[key] = true
			}
		}
	}
	return keys
}

var (
	fileMark    = regexp.MustCompile(`(?m)^<!-- file: (.+) -->$`)
	markedBlock = regexp.MustCompile("(?s)^\n\n```[a-z]*\n(.*?\n)```\n")
)

// projects loads the projects that pages show in full. A comment
// <!-- file: mola.yaml --> before a block says that it is that whole file. It
// can have several names, for files with the same content. Files belong together
// until a name comes a second time.
func (d *docs) projects(t *testing.T) {
	for _, name := range d.names {
		text := d.texts[name]
		var files []string
		dir := ""
		load := func() {
			if len(files) == 0 {
				return
			}
			p, err := config.Load(dir)
			if err != nil {
				d.problem(name, "the project with %s doesn't load: %v", strings.Join(files, " and "), err)
			} else if warnings, err := checkFlows(p); err != nil || len(warnings) > 0 {
				d.problem(name, "mola validate finds a mistake in the project with %s: %q %v", strings.Join(files, " and "), warnings, err)
			}
			files = nil
		}
		for _, m := range fileMark.FindAllStringSubmatchIndex(text, -1) {
			names := strings.Fields(text[m[2]:m[3]])
			block := markedBlock.FindStringSubmatch(text[m[1]:])
			if block == nil {
				d.problem(name, "no block of code after the mark of %s", strings.Join(names, " and "))
				continue
			}
			if slices.Contains(files, names[0]) {
				load()
			}
			if len(files) == 0 {
				dir = t.TempDir()
			}
			files = append(files, names...)
			for _, file := range names {
				to := filepath.Join(dir, file)
				err := os.MkdirAll(filepath.Dir(to), 0o700)
				if err == nil {
					err = os.WriteFile(to, []byte(block[1]), 0o600)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
		}
		load()
	}
}
