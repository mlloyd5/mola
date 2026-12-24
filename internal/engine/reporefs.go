package engine

import (
	"fmt"
	"text/template/parse"
)

// checkRepoRefs fails a template that names an undeclared repo. The template
// engine renders a missing map key as "<no value>" instead of failing, and
// that would reach the agent in a prompt. Event data can have a Repos field
// too, so paths relative to a changed dot (inside range and with) are skipped.
func checkRepoRefs(n parse.Node, topDot bool, repos map[string]any) error {
	var err error
	walk := func(topDot bool, nodes ...parse.Node) {
		for _, n := range nodes {
			if err == nil {
				err = checkRepoRefs(n, topDot, repos)
			}
		}
	}
	list := func(topDot bool, l *parse.ListNode) {
		if l != nil {
			walk(topDot, l.Nodes...)
		}
	}
	name := ""
	switch n := n.(type) {
	case *parse.ListNode:
		list(topDot, n)
	case *parse.ActionNode:
		walk(topDot, n.Pipe)
	case *parse.PipeNode:
		for _, c := range n.Cmds {
			walk(topDot, c.Args...)
		}
	case *parse.IfNode:
		walk(topDot, n.Pipe)
		list(topDot, n.List)
		list(topDot, n.ElseList)
	case *parse.RangeNode:
		walk(topDot, n.Pipe)
		list(false, n.List)
		list(topDot, n.ElseList)
	case *parse.WithNode:
		walk(topDot, n.Pipe)
		list(false, n.List)
		list(topDot, n.ElseList)
	case *parse.ChainNode: // (index .Steps "my-step").WinnerRepos.lib
		walk(topDot, n.Node)
		if len(n.Field) > 1 && n.Field[0] == "WinnerRepos" {
			name = n.Field[1]
		}
	case *parse.FieldNode:
		if topDot {
			name = repoRef(n.Ident)
		}
	case *parse.VariableNode:
		if n.Ident[0] == "$" {
			name = repoRef(n.Ident[1:])
		}
	}
	if _, ok := repos[name]; err == nil && name != "" && !ok {
		err = fmt.Errorf("unknown repo %q", name)
	}
	return err
}

// repoRef returns the repo name that a field path from the template's root
// data reads, or "".
func repoRef(path []string) string {
	switch {
	case len(path) > 1 && path[0] == "Repos":
		return path[1]
	case len(path) > 2 && path[0] == "Last" && path[1] == "WinnerRepos":
		return path[2]
	case len(path) > 3 && path[0] == "Steps" && path[2] == "WinnerRepos":
		return path[3]
	}
	return ""
}
