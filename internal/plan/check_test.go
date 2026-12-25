package plan

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
)

func testProject() *config.Project {
	return &config.Project{
		Tickets: config.Tickets{ApproveLabel: "approved", Stages: []string{"build", "review"}},
		Checks:  map[string]config.Check{"unit": {Run: "go test ./..."}},
		Flows: map[string]*config.Flow{
			"build": {Steps: []*config.Step{{ID: "a", Agent: "x", StepHooks: config.StepHooks{After: []config.Hook{{Name: "h", Check: "{{ .Event.check }}"}}}}}},
			"fix":   {Steps: []*config.Step{{ID: "a", Agent: "x"}}},
		},
		Agents: map[string]config.Agent{"x": {Harness: "echo"}},
		Routes: []config.Route{
			{Match: &config.Match{Type: []string{"bug"}}, Flow: "fix"},
			{Match: &config.Match{Type: []string{"bug", "feature", "task"}}, Flow: "build"},
		},
	}
}

func TestCheck(t *testing.T) {
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	for name, tt := range map[string]struct {
		body string
		want []string // every problem, in order
	}{
		"fine":              {"### a: x\n\n### b: x\nafter: a\n", nil},
		"duplicate key":     {"### a: x\n\n### a: y\n", []string{"line 7: task a is already on line 5"}},
		"unknown after":     {"### a: x\nafter: [b]\n", []string{`line 5: a comes after "b", which isn't a task`}},
		"after itself":      {"### a: x\nafter: a\n", []string{"line 5: these tasks wait for each other, so none can start: a → a"}},
		"cycle":             {"### a: x\nafter: c\n\n### b: x\nafter: a\n\n### c: x\nafter: b\n", []string{"line 5: these tasks wait for each other, so none can start: a → c → b → a"}},
		"type":              {"### a: x\ntype: story\n", []string{`line 5: unknown type "story"`}},
		"epic":              {"### a: x\ntype: epic\n", []string{"line 5: a task can't be an epic"}},
		"priority":          {"### a: x\npriority: 5\n", []string{"line 5: priority 5 is outside"}},
		"no route":          {"### a: x\ntype: chore\nlabels: [z]\n", []string{"line 5: no route in mola.yaml matches a (type chore, priority 2, labels z stage:build)"}},
		"approval":          {"### a: x\nlabels: approved\n", []string{"line 5: a plan can't approve its own tasks"}},
		"our label":         {"### a: x\nlabels: ['plan:c', 'task:b', 'check:d']\n", []string{"line 5: labels that start with plan:", "line 5: labels that start with task:", "line 5: labels that start with check:"}},
		"stage":             {"### a: x\nlabels: 'stage:ship'\n", []string{"line 5: stage ship isn't in tickets.stages (build, review)"}},
		"two stages":        {"### a: x\nlabels: ['stage:build', 'stage:review']\n", []string{"line 5: a task has one stage label at most"}},
		"check":             {"### a: x\ncheck: unit\n", nil},
		"unknown check":     {"### a: x\ncheck: units\n", []string{`line 5: unknown check "units" (mola.yaml has unit)`}},
		"check nobody runs": {"### a: x\ntype: bug\ncheck: unit\n", []string{"line 5: warning: flow fix doesn't run check unit"}},
		"check command":     {"### a: x\ncheck: rm -rf /\n", []string{"line 5: check is the name of a check"}},
		"escape in a list":  {"### a: x\nlabels: [\"a\\e[2J\"]\n", []string{"line 5: labels has an empty entry"}},
		"escape in a type":  {"### a: x\ntype: \"\\e[2J\"\n", []string{`line 5: unknown type "\x1b[2J"`}},
		"template":          {"### a: " + templateTask + "\n", []string{"line 5: this is still the template's task"}},
		"secret":            {"### a: x\n\nUse " + secret + "\n", []string{"line 7: a likely secret"}},
		"secret in title":   {"### a: " + secret + "\n", []string{"line 5: a likely secret"}},
		"overlap":           {"### a: x\nfiles: src/**\n\n### b: x\nfiles: [src/a/*.go]\n", []string{"line 8: warning: a and b may change the same files (src/** and src/a/*.go)"}},
		"overlap ordered":   {"### a: x\nfiles: s\n\n### b: x\nafter: a\n\n### c: x\nafter: b\nfiles: s\n", nil},
	} {
		t.Run(name, func(t *testing.T) {
			_, ps := Check(testProject(), "x", []byte(tasks(tt.body)))
			if len(ps) != len(tt.want) {
				t.Fatalf("got %q, want %q", ps, tt.want)
			}
			for i, p := range ps {
				if !strings.HasPrefix(p.String(), tt.want[i]) {
					t.Errorf("got %q, want %q", p, tt.want[i])
				}
				if strings.Contains(p.String(), "\x1b") {
					t.Errorf("not fit to print: %q", p)
				}
				if strings.Contains(p.String(), secret) {
					t.Errorf("the message shows the secret: %q", p)
				}
			}
		})
	}
}

// A route may match the labels that apply adds.
func TestCheckRoutesByPlanLabels(t *testing.T) {
	p := testProject()
	for _, label := range []string{"plan:x", "task:a", "check:unit", "stage:build"} {
		p.Routes = []config.Route{{Match: &config.Match{Labels: []string{label}}, Flow: "build"}}
		if _, ps := Check(p, "x", []byte(tasks("### a: x\ncheck: unit\n"))); Failed(ps) {
			t.Errorf("%s: %q", label, ps)
		}
	}
}

func TestCheckNoRoutes(t *testing.T) {
	_, ps := Check(&config.Project{}, "x", []byte(tasks("### a: x\n\n### b: x\n")))
	if len(ps) != 1 || !strings.Contains(ps[0].Text, "no routes") {
		t.Error(ps)
	}
}

func TestTemplateOnlyNeedsATask(t *testing.T) {
	for _, title := range []string{"Export", "a: b # c", "- 'x'", "yes", "two\nlines"} {
		s, err := Template(title)
		if err != nil {
			t.Fatal(err)
		}
		pl, ps := Check(testProject(), "x", []byte(s))
		if len(ps) != 1 || !strings.Contains(ps[0].Text, "template's task") {
			t.Errorf("%q: %q", title, ps)
		}
		if want := strings.Join(strings.Fields(title), " "); pl.Title != want {
			t.Errorf("title %q, want %q", pl.Title, want)
		}
	}
}

func TestOverlap(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		want bool
	}{
		{"a.go", "a.go", true},
		{"a.go", "b.go", false},
		{"./a.go", "a.go", true},
		{"src", "src/a/b.go", true},
		{"src/", "src/a", true},
		{"src", "srcs/a", false},
		{"src/*", "src/a/b", true}, // src/a may be the directory
		{"src/*.go", "src/*.md", false},
		{"src/a*", "src/*b", true},
		{"**/x.go", "a/b/x.go", true},
		{"**/x.go", "y/**", true},
		{"a/**/z", "a/z", true},
		{"a/**/z", "b/**/z", false},
		{"[ab].go", "c.go", true}, // classes count as any character
		{"?.go", "ab.go", false},
		{"*", "anything/at/all", true},
	} {
		if got := (&matcher{}).overlap(tt.a, tt.b); got != tt.want {
			t.Errorf("overlap(%q, %q) = %v", tt.a, tt.b, got)
		}
		if got := (&matcher{}).overlap(tt.b, tt.a); got != tt.want {
			t.Errorf("overlap(%q, %q) = %v", tt.b, tt.a, got)
		}
	}
}

// A plan full of wildcards must not keep the check busy for minutes.
func TestOverlapGivesUp(t *testing.T) {
	var b strings.Builder
	for i := range maxTasks {
		fmt.Fprintf(&b, "### t%d: x\nfiles: [", i)
		for j := range maxList {
			fmt.Fprintf(&b, "'%s%d/%s%d', ", strings.Repeat("*/", 10), i, strings.Repeat("a*", 14), j)
		}
		b.WriteString("]\n\n")
	}
	_, ps := Check(testProject(), "x", []byte(tasks(b.String())))
	if len(ps) != 1 || !strings.Contains(ps[0].String(), "warning: there are too many files patterns") {
		t.Errorf("%q", ps)
	}
}

func TestChangedLines(t *testing.T) {
	got := changedLines("a\nb\nc\nd", "a\nx\nc\ny\nd")
	if want := []string{"      - b", "      + x", "      + y"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	if got := changedLines("", "a\n\nb"); !slices.Equal(got, []string{"      + a", "      +", "      + b"}) {
		t.Errorf("%q", got)
	}
}
