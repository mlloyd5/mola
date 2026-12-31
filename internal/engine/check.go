package engine

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"text/template"
	"text/template/parse"

	"github.com/mlloyd5/mola/internal/config"
)

// CheckTemplates looks at every template that a step fills in, without running
// anything. It fails for one that can never be filled in, and warns about
// fields that Mola doesn't have and steps that the flow doesn't have. What an
// event or a step's JSON holds is known only in a run.
//
// It isn't part of loading a project: the other flows still work, and a
// prompt_file is read again for each call.
func CheckTemplates(p *config.Project) (warnings []string, err error) {
	for _, name := range slices.Sorted(maps.Keys(p.Harnesses)) {
		for _, arg := range p.Harnesses[name].Command {
			if _, err := template.New("command").Parse(arg); err != nil {
				return nil, fmt.Errorf("harness %s: %w", name, err)
			}
		}
	}
	repos := map[string]any{}
	for name := range p.Repos {
		repos[name] = ""
	}
	for _, name := range slices.Sorted(maps.Keys(p.Flows)) {
		fl := p.Flows[name]
		for _, st := range fl.Steps {
			templates, err := stepTemplates(p, fl, st)
			if err != nil {
				return nil, fmt.Errorf("flow %s: step %s: %w", name, st.ID, err)
			}
			for _, t := range templates {
				parsed, err := parseTemplate(t.name, t.text)
				if err != nil {
					return nil, fmt.Errorf("flow %s: step %s: %w", name, st.ID, err)
				}
				if err := checkRepoRefs(parsed.Root, repos); err != nil {
					return nil, fmt.Errorf("flow %s: step %s: %s: %w; add it to repos in mola.yaml", name, st.ID, t.name, err)
				}
				for _, problem := range unknownFields(parsed.Root, fl) {
					w := fmt.Sprintf("%s: step %s: %s reads %s", name, st.ID, t.name, problem)
					if !slices.Contains(warnings, w) {
						warnings = append(warnings, w)
					}
				}
			}
		}
	}
	return warnings, nil
}

type stepTemplate struct{ name, text string }

// stepTemplates lists what a run fills in for a step.
func stepTemplates(p *config.Project, fl *config.Flow, st *config.Step) ([]stepTemplate, error) {
	var out []stepTemplate
	add := func(name, text string) {
		if t := (stepTemplate{name, text}); text != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	prompt := func(inline, file string) error {
		text, name, err := (&Engine{Project: p}).promptSource("prompt", inline, file)
		add(name, text)
		return err
	}
	// A pool leaves the workdir to the member it picks.
	workdir := func(agent string) {
		for _, name := range append([]string{agent}, p.Agents[agent].Pool...) {
			add("workdir of agent "+name, p.Agents[name].Workdir)
		}
	}
	for _, plan := range p.HookPlans(fl) {
		for _, h := range plan.Hooks {
			if plan.Step == st.ID {
				add("check of hook "+h.Name, h.Check)
			}
		}
	}
	add("review_input", st.ReviewInput)
	add("review_base", st.ReviewBase)
	switch st.Kind {
	case config.KindPrompt:
		if st.Workdir == "" {
			workdir(st.Agent)
		}
		add("workdir", st.Workdir)
		return out, prompt(st.Prompt, st.PromptFile)
	case config.KindShell:
		add("shell", st.Shell)
	case config.KindGate:
		add("gate", st.Gate)
	case config.KindScore:
		add("score", st.Score)
	case config.KindAccept:
		add("workdir", st.Accept.Workdir)
	case config.KindParallel:
		pa := st.Parallel
		add("score", pa.Score)
		add("judge_prompt", pa.JudgePrompt)
		workdir(pa.Judge)
		for _, b := range pa.Resolved() {
			if b.Workdir == "" && pa.Experiment == "" {
				add("workdir of agent "+b.Agent, p.Agents[b.Agent].Workdir)
			}
			add("workdir", b.Workdir)
			if err := prompt(b.Prompt, b.PromptFile); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// unknownFields lists what a template reads that no run can give it.
func unknownFields(root parse.Node, fl *config.Flow) []string {
	var out []string
	check := func(path []string) {
		if why := unknownField(path, fl); why != "" {
			out = append(out, why)
		}
	}
	walkTemplate(root, true, func(n parse.Node, topDot bool) {
		switch n := n.(type) {
		case *parse.CommandNode:
			check(indexedStep(n, topDot))
		case *parse.ChainNode:
			if pipe, ok := n.Node.(*parse.PipeNode); ok && len(pipe.Cmds) == 1 {
				if step := indexedStep(pipe.Cmds[0], topDot); step != nil && fl.Step(step[1]) != nil {
					check(append(step, n.Field...))
				}
			}
		default:
			check(rootPath(n, topDot))
		}
	})
	return out
}

// indexedStep is the path of index .Steps "my-step", or nil.
func indexedStep(n *parse.CommandNode, topDot bool) []string {
	if len(n.Args) != 3 {
		return nil
	}
	f, ok := n.Args[0].(*parse.IdentifierNode)
	steps := rootPath(n.Args[1], topDot)
	id, text := n.Args[2].(*parse.StringNode)
	if !ok || f.Ident != "index" || len(steps) != 1 || steps[0] != "Steps" || !text {
		return nil
	}
	return []string{"Steps", id.Text}
}

func unknownField(path []string, fl *config.Flow) string {
	t := reflect.TypeFor[*Context]()
	for i, name := range path {
		if t.Kind() == reflect.Interface {
			return "" // whatever the event or the agent put there
		}
		if t.Kind() != reflect.Pointer {
			t = reflect.PointerTo(t)
		}
		if m, ok := t.MethodByName(name); ok {
			t = m.Type.Out(0)
			continue
		}
		t = t.Elem()
		switch t.Kind() {
		case reflect.Map:
			if i == 1 && path[0] == "Steps" && fl.Step(name) == nil {
				return fmt.Sprintf(".Steps.%s, but the flow has no step %[1]s", name)
			}
			t = t.Elem()
			continue
		case reflect.Struct:
			if f, ok := t.FieldByName(name); ok && f.IsExported() {
				t = f.Type
				continue
			}
		}
		return "." + strings.Join(path[:i+1], ".") + ", which Mola doesn't have"
	}
	return ""
}
