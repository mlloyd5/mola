package engine

import (
	"fmt"
	"text/template/parse"
)

// checkRepoRefs fails a template that names an undeclared repo. The template
// engine renders a missing map key as "<no value>" instead of failing, and
// that would reach the agent in a prompt. Event data can have a Repos field
// too, so paths relative to a changed dot (inside range and with) are skipped.
func checkRepoRefs(n parse.Node, repos map[string]any) error {
	var err error
	walkTemplate(n, true, func(n parse.Node, topDot bool) {
		name := ""
		switch n := n.(type) {
		case *parse.ChainNode: // (index .Steps "my-step").WinnerRepos.lib
			if len(n.Field) > 1 && n.Field[0] == "WinnerRepos" {
				name = n.Field[1]
			}
		default:
			name = repoRef(rootPath(n, topDot))
		}
		if _, ok := repos[name]; err == nil && name != "" && !ok {
			err = fmt.Errorf("unknown repo %q", name)
		}
	})
	return err
}

// walkTemplate calls visit for n and all nodes in it. topDot says whether the
// dot is still the template's root data there.
func walkTemplate(n parse.Node, topDot bool, visit func(n parse.Node, topDot bool)) {
	list := func(topDot bool, l *parse.ListNode) {
		if l != nil {
			walkTemplate(l, topDot, visit)
		}
	}
	visit(n, topDot)
	switch n := n.(type) {
	case *parse.ListNode:
		for _, n := range n.Nodes {
			walkTemplate(n, topDot, visit)
		}
	case *parse.ActionNode:
		walkTemplate(n.Pipe, topDot, visit)
	case *parse.PipeNode:
		for _, c := range n.Cmds {
			walkTemplate(c, topDot, visit)
		}
	case *parse.CommandNode:
		for _, a := range n.Args {
			walkTemplate(a, topDot, visit)
		}
	case *parse.IfNode:
		walkTemplate(n.Pipe, topDot, visit)
		list(topDot, n.List)
		list(topDot, n.ElseList)
	case *parse.RangeNode:
		walkTemplate(n.Pipe, topDot, visit)
		list(false, n.List)
		list(topDot, n.ElseList)
	case *parse.WithNode:
		walkTemplate(n.Pipe, topDot, visit)
		list(false, n.List)
		list(topDot, n.ElseList)
	case *parse.ChainNode:
		walkTemplate(n.Node, topDot, visit)
	}
}

// rootPath returns the fields that a node reads from the template's root data,
// or nil.
func rootPath(n parse.Node, topDot bool) []string {
	switch n := n.(type) {
	case *parse.FieldNode:
		if topDot {
			return n.Ident
		}
	case *parse.VariableNode:
		if n.Ident[0] == "$" {
			return n.Ident[1:]
		}
	}
	return nil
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
