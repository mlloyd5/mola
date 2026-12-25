package plan

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const head = "---\ntitle: Export\n---\n"

// tasks is a plan with body under ## Tasks, which is line 4.
func tasks(body string) string { return head + "## Tasks\n" + body }

func TestParse(t *testing.T) {
	src := "\ufeff" + strings.ReplaceAll(`---
title: "CSV: export"
---
Some words first.

## Problem

People copy numbers by hand.

<!-- not for agents
### ghost: nor this -->

## Approach
Stream it.

### A detail

## Open questions
- Which columns?

## Tasks

### api: Add the endpoint ##
type: feature
priority: 1
files: [internal/api/**, go.mod]
labels: billing
check: unit

Write `+"`GET /export`"+`.

#### Notes
`+"```md\n### not-a-task: in code\n```"+`

**Done when:** it streams
- a test proves it

### docs: Say how

type: chore
after: api

Done when:
the page exists

## Later
Maybe XLSX.
`, "\n", "\r\n")
	pl, ps := Parse([]byte(src))
	if len(ps) > 0 {
		t.Fatal(ps)
	}
	one := 1
	want := &Plan{
		Title:       "CSV: export",
		Description: "Some words first.\n\n## Problem\n\nPeople copy numbers by hand.\n\n## Approach\n\nStream it.\n\n### A detail\n\n## Later\n\nMaybe XLSX.",
		Questions:   19,
		Tasks: []Task{
			{Key: "api", Title: "Add the endpoint", Type: "feature", Priority: &one, Files: []string{"internal/api/**", "go.mod"},
				Labels: []string{"billing"}, Check: "unit", Line: 23,
				Description: "Write `GET /export`.\n\n#### Notes\n```md\n### not-a-task: in code\n```",
				Acceptance:  "it streams\n- a test proves it"},
			{Key: "docs", Title: "Say how", Type: "chore", After: []string{"api"}, Line: 40, Acceptance: "the page exists"},
		},
	}
	if !reflect.DeepEqual(pl, want) {
		t.Errorf("got  %+v\nwant %+v", pl, want)
	}
}

// Each problem must name the line to look at.
func TestParseProblems(t *testing.T) {
	long := strings.Repeat("x", maxTitle+1)
	for name, tt := range map[string]struct{ src, want string }{
		"empty":               {"", "line 1: a plan starts with its title"},
		"no front matter":     {"# Export\n\n## Tasks\n### a: b\n", "line 1: a plan starts with its title"},
		"front never closed":  {"---\ntitle: x\n## Tasks\n### a: b\n", "line 1: a plan starts with its title"},
		"no title":            {"---\n---\n## Tasks\n### a: b\n", "line 2: the title is empty"},
		"escape in the title": {"---\ntitle: \"a\\e[2J\"\n---\n## Tasks\n### a: b\n", "line 2: a title must be one line"},
		"unknown front field": {"---\ntitle: x\nflow: build\n---\n## Tasks\n### a: b\n", `line 3: unknown setting "flow" (want title)`},
		"two documents":       {tasks("### a: b\ntype: bug\n--- \ntype: task\n"), "line 6: these settings must be one list"},
		"no tasks section":    {head + "## Problem\nx\n", "there is no ## Tasks section"},
		"no tasks":            {tasks("text\n"), "line 4: no tasks; start each with"},
		"two tasks sections":  {tasks("### a: b\n\n## Tasks\n### c: d\n"), "line 7: a second Tasks section"},
		"text before tasks":   {tasks("text\n### a: b\n"), "line 4: warning: the text between"},
		"no key":              {tasks("### Add it\n"), "line 5: a task's heading is ### key: title"},
		"bad key":             {tasks("### Add_It: x\n"), "line 5: a task's heading is ### key: title"},
		"path as key":         {tasks("### ../../etc: x\n"), "line 5: a task's heading is ### key: title"},
		"no task title":       {tasks("### a:\n"), "line 5: the title is empty"},
		"long title":          {tasks("### a: " + long + "\n"), "line 5: the title has more than 200 characters"},
		"no space":            {tasks("### a: b\n\n###c: d\n"), "line 7: put a space after the # signs"},
		"unknown setting":     {tasks("### a: b\ntype: bug\nowner: me\n"), `line 7: unknown setting "owner" (want type, priority, after, files, labels, check)`},
		"setting twice":       {tasks("### a: b\ntype: bug\ntype: task\n"), "line 7: mapping key \"type\" already defined"},
		"wrong type":          {tasks("### a: b\npriority: high\n"), "line 6: \"high\" isn't a whole number"},
		"text as settings":    {tasks("### a: b\nJust do it.\n"), "line 6: settings are name: value lines"},
		"list as settings":    {tasks("### a: b\n- do it\n"), "line 6: settings are name: value lines"},
		"setting after a gap": {tasks("### a: b\ntype: bug\n\nafter: c\n"), "line 8: after: is below a blank line"},
		"gap and comment":     {tasks("### a: b\ntype: bug\n\n<!-- x -->\nafter: c\n"), "line 9: after: is below a blank line"},
		"list after a gap":    {tasks("### a: b\nafter:\n\n- c\n"), "line 8: this list is below a blank line"},
		"list with a gap":     {tasks("### a: b\nafter: # x\n  - c\n\n  - d\n"), "line 9: this list is below a blank line"},
		"list after comment":  {tasks("### a: b\nafter:\n<!-- x -->\n\n- c\n"), "line 9: this list is below a blank line"},
		"bad after a comment": {tasks("### a: b\ntype: bug\n<!-- x\n\ny -->\nowner: me\n"), `line 10: unknown setting "owner"`},
		"task cut off":        {tasks("### a: b\n\n## Details\nx\n\n### c: d\nafter: a\n"), "line 10: this task would get no ticket, since the heading on line 7"},
		"cut off by question": {tasks("### a: b\n\n## Open questions\n\n### c: d\n"), "line 9: this task would get no ticket"},
		"done when cut off":   {tasks("### a: b\n\n## Details\nx\n\nDone when: y\n"), "line 10: warning: this goes to the epic"},
		"task before tasks":   {head + "## Approach\n### c: d\n## Tasks\n### a: b\n", "line 5: warning: this looks like a task"},
		"open fence":          {tasks("### a: b\n\n```\n### c: d\n"), "line 7: this code block is never closed"},
		"open comment":        {tasks("### a: b\n\n<!-- x\n### c: d\n"), "line 7: this comment is never closed"},
		"inline comment":      {tasks("### a: b\n\nDo it <!-- and more -->\n"), "line 7: warning: a comment inside a line"},
		"escape":              {tasks("### a: \x1b[2Jb\n"), "line 5: a hidden or control character (U+001B)"},
		"bidi":                {tasks("### a: b\n\nx\u202ey\n"), "line 7: a hidden or control character (U+202E)"},
		"tag characters":      {tasks("### a: b\n\nx\U000E0041\n"), "line 7: a hidden or control character (U+E0041)"},
		"bare return":         {tasks("### a: b\rc\n"), "line 5: a hidden or control character (U+000D)"},
		"not text":            {head + "\xff\xfe", "isn't valid UTF-8"},
		"too large":           {tasks("### a: b\n\n" + strings.Repeat("x", maxBytes)), "a plan at most 131072"},
		"task too large":      {tasks("### a: b\n\n" + strings.Repeat("x", maxTaskText+1)), "line 5: this task has more than 32 KB"},
		"long entry":          {tasks("### a: b\nfiles: [" + strings.Repeat("x", maxEntry+1) + "]\n"), "line 5: files has an entry of more than"},
		"entry on two lines":  {tasks("### a: b\nlabels: [\"x\\ny\"]\n"), "line 5: labels has an empty entry"},
	} {
		t.Run(name, func(t *testing.T) {
			_, ps := Parse([]byte(tt.src))
			if !slices.ContainsFunc(ps, func(p Problem) bool {
				return strings.HasPrefix(p.String(), tt.want) || strings.Contains(p.String(), tt.want) && p.Line == 0
			}) {
				t.Errorf("want %q in %q", tt.want, ps)
			}
		})
	}
}

func TestParseLimitsTasks(t *testing.T) {
	var b strings.Builder
	for i := range maxTasks + 1 {
		fmt.Fprintf(&b, "### t%d: x\n\n", i)
	}
	pl, ps := Parse([]byte(tasks(b.String())))
	if len(pl.Tasks) != maxTasks || !Failed(ps) {
		t.Errorf("%d tasks, problems %v", len(pl.Tasks), ps)
	}
}

// Text that only looks like settings or structure stays text.
func TestParseText(t *testing.T) {
	for name, tt := range map[string]struct{ body, description, acceptance string }{
		"no settings":          {"\nDo it.\n", "Do it.", ""},
		"comment in one line":  {"\n<!-- a --> <!-- b -->\nDo it.\n", "Do it.", ""},
		"text after a comment": {"\n<!-- a --> Do it.\n", "Do it.", ""},
		"fence in a comment":   {"\n<!--\n```\n-->\nDo it.\n", "Do it.", ""},
		"comment in code":      {"\n```\n<!-- a\n```\n", "```\n<!-- a\n```", ""},
		"longer fence":         {"\n````\n```\n### x: y\n````\n", "````\n```\n### x: y\n````", ""},
		"tilde fence":          {"\n~~~\n## Tasks\n~~~\n", "~~~\n## Tasks\n~~~", ""},
		"done when in code":    {"\n```\nDone when:\n```\n", "```\nDone when:\n```", ""},
		"done when in a line":  {"\nIt is done when: never.\n", "It is done when: never.", ""},
		"last done when":       {"\nDone when: a\n\ndone when:\nb\n", "Done when: a", "b"},
		"bold, colon outside":  {"\n**Done when**: a\n", "", "a"},
		"italics":              {"\n*Done when:* a\n", "", "a"},
		"italics, underscores": {"\n_Done when:_\na\n", "", "a"},
		"bold italics":         {"\n***Done when***: a\n", "", "a"},
		"done when, no colon":  {"\n**Done when** a\n", "**Done when** a", ""},
		"comment, then text":   {"<!-- a -->\nDo it.\n", "Do it.", ""},
		"setting in code":      {"type: bug\n\n```\nafter: x\n```\n", "```\nafter: x\n```", ""},
		"setting further down": {"type: bug\n\nDo it.\n\nafter: x\n", "Do it.\n\nafter: x", ""},
		"indented code":        {"\n    ### x: y\n", "    ### x: y", ""},
	} {
		t.Run(name, func(t *testing.T) {
			pl, ps := Parse([]byte(tasks("### a: b\n" + tt.body)))
			if len(ps) > 0 || len(pl.Tasks) != 1 {
				t.Fatal(pl, ps)
			}
			if got := pl.Tasks[0]; got.Description != tt.description || got.Acceptance != tt.acceptance {
				t.Errorf("description %q, acceptance %q", got.Description, got.Acceptance)
			}
		})
	}
}

// A comment among the settings is only a note: those below it still count.
func TestParseCommentAmongSettings(t *testing.T) {
	for _, note := range []string{"<!-- wait for one -->", "<!-- wait\n\nfor one -->", "<!-- a -->\n  <!-- b -->"} {
		pl, ps := Parse([]byte(tasks("### a: b\ntype: bug\n" + note + "\nafter:\n  - c\n<!-- and -->\n  - d\npriority: 0\n<!-- end -->\n\nDo it.\n")))
		if len(ps) > 0 {
			t.Fatal(ps)
		}
		if a := pl.Tasks[0]; !slices.Equal(a.After, []string{"c", "d"}) || a.Priority == nil || *a.Priority != 0 || a.Description != "Do it." {
			t.Errorf("%q: %+v", note, a)
		}
	}
}

func TestQuestions(t *testing.T) {
	for text, want := range map[string]int{"": 0, "None.": 0, "- none": 0, "\n- Which?": 6, "None of the columns are known": 5} {
		pl, _ := Parse([]byte(head + "## Open questions\n" + text + "\n\n## Tasks\n### a: b\n"))
		if pl.Questions != want {
			t.Errorf("%q: line %d, want %d", text, pl.Questions, want)
		}
	}
}

func FuzzParse(f *testing.F) {
	tmpl, err := Template("x: y")
	if err != nil {
		f.Fatal(err)
	}
	for _, s := range []string{tmpl, tasks("### a: b\nafter: [c]\n\nx\nDone when: y\n"), head + "<!--", tasks("```\n### a"), "---\n\n---", tasks("### a: b\n&a [*a]\n"),
		tasks("### a: b\n%YAML 1.1\n---\n"), tasks("### a: b\n\n*Done when:* x\n"), tasks("### a: b\n\n***Done when***:\n## _Done when:_\n### c: d\n"),
		tasks("### a: b\ntype: bug\n<!-- x -->\nafter: c\n\ntype: x\n")} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		pl, ps := Parse(b)
		if pl == nil && !Failed(ps) {
			t.Fatal("no plan and no reason")
		}
		lines := strings.Count(string(b), "\n") + 1
		for _, p := range ps {
			if p.Line < 0 || p.Line > lines {
				t.Fatalf("%q names a line outside the file's %d", p, lines)
			}
		}
		if pl != nil && !Failed(ps) && (pl.Title == "" || len(pl.Tasks) == 0) {
			t.Fatal("a plan with nothing in it passed")
		}
	})
}
