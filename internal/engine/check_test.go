package engine

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
)

func templateProject(t *testing.T, steps string) *config.Project {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{
		"mola.yaml":       "repos: {lib: .}\nharnesses: {cat: {command: [cat, '{{ .Model }}']}}\nagents:\n  a: {harness: echo}\n  w: {harness: echo, workdir: '{{ .Evnt }}'}\n  bad: {harness: echo, workdir: '{{ if }}'}\n  p: {pool: [a, w]}\n",
		"flows/f.yaml":    "steps:\n" + steps,
		"prompts/bad.md":  "one\n{{ .Event.x ",
		"prompts/good.md": "{{ .Event.x.y }}{{ .Vars.z }}",
	} {
		path := filepath.Join(dir, name)
		must(t, os.MkdirAll(filepath.Dir(path), 0o700))
		must(t, os.WriteFile(path, []byte(text), 0o600))
	}
	p, err := config.Load(dir) // which has to accept all of them
	if err != nil {
		t.Fatal(steps, err)
	}
	return p
}

func TestCheckTemplatesRefuses(t *testing.T) {
	for steps, want := range map[string]string{
		"  s: {shell: 'echo {{ .Event.x '}\n":                                                                                 "flow f: step s: template: shell:1: unclosed action",
		"  s: {gate: '{{ nope }}', then: done, else: done}\n":                                                                 `function "nope" not defined`,
		"  s: {shell: '{{ .Steps.my-step }}'}\n":                                                                              "bad character",
		"  s: {agent: a, prompt_file: prompts/bad.md}\n":                                                                      "prompts/bad.md:2",
		"  s: {agent: a, prompt: x, workdir: '{{ end }}'}\n":                                                                  "workdir:1",
		"  s: {agent: bad, prompt: x}\n":                                                                                      "workdir of agent bad:1",
		"  s: {agent: a, prompt: x, output: review, review_input: '{{'}\n":                                                    "review_input:1",
		"  s: {parallel: {agent: a, count: 1, prompt: '{{'}}\n":                                                               "prompt:1",
		"  s: {parallel: {agent: a, count: 1, prompt: x, select: best, score: '{{'}}\n":                                       "score:1",
		"  s: {parallel: {agent: a, count: 1, prompt: x, select: judge, judge: a, judge_prompt: '{{'}}\n":                     "judge_prompt:1",
		"  s: {shell: 'ls {{ .Repos.lib }} {{ .Repos.sdk }}'}\n":                                                              `step s: shell: unknown repo "sdk"; add it to repos`,
		"  s: {shell: x, next: t}\n  t: {shell: '{{ range .Event.l }}{{ (index .Steps \"s\").WinnerRepos.sdk }}{{ end }}'}\n": `unknown repo "sdk"`,
	} {
		if _, err := CheckTemplates(templateProject(t, steps)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %s", steps, err, want)
		}
	}
}

func TestCheckTemplatesWarns(t *testing.T) {
	for _, c := range []struct {
		step string
		want []string
	}{
		{"{agent: a, prompt_file: prompts/good.md}", nil},
		{"{shell: '{{ .Event.any.thing }} {{ .Steps.s.JSON.a.b }} {{ .Last.Output }} {{ .Steps.s }} {{ .Cost }} {{ $.RunID }} {{ .Branch.Index }} {{ .Steps.s.Votes.x.Count }} {{ .Steps.s.Complete }}'}", nil},
		// Inside these the dot is something else.
		{"{shell: '{{ range .Event.list }}{{ .Evnt }}{{ end }}{{ with .Steps.s }}{{ .Output }}{{ end }}'}", nil},
		{"{shell: '{{ .Evnt.x }}{{ .Evnt.x }}'}", []string{"f: step s: shell reads .Evnt, which Mola doesn't have"}},
		{"{shell: '{{ range .Event.list }}{{ $.Evnt }}{{ end }}'}", []string{"shell reads .Evnt,"}},
		{"{shell: '{{ .Last.Outptu }}{{ .Steps.s.Outptu }}'}", []string{"reads .Last.Outptu,", "reads .Steps.s.Outptu,"}},
		{"{shell: '{{ with .Steps.gone }}{{ .Output }}{{ end }}'}", []string{"reads .Steps.gone, but the flow has no step gone"}},
		{"{shell: '{{ (index .Steps \"no-step\").Output }}{{ (index .Steps \"s\").Outptu }}'}", []string{"but the flow has no step no-step", "reads .Steps.s.Outptu,"}},
		{"{agent: p, prompt: x}", []string{"workdir of agent w reads .Evnt"}},
		{"{agent: p, prompt: x, workdir: .}", nil},
		{"{agent: a, prompt: x, after: [{name: h, check: '{{ .Evnt }}'}]}", []string{"check of hook h reads .Evnt"}},
	} {
		got, err := CheckTemplates(templateProject(t, "  s: "+c.step+"\n"))
		if err != nil || len(got) != len(c.want) || !slices.EqualFunc(got, c.want, strings.Contains) {
			t.Errorf("%s: %q %v", c.step, got, err)
		}
	}
}
