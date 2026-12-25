package config

import (
	"strings"
	"testing"
)

func TestStages(t *testing.T) {
	for _, tt := range []struct {
		stages, want string
	}{
		{"[build, review]", ""},
		{"[build, build]", "build is listed twice"},
		{"[Build]", `"Build" must be`},
		{"['a b']", `"a b" must be`},
		{"['']", `"" must be`},
	} {
		_, err := Load(routeProject(t, "tickets: {source: native, stages: "+tt.stages+"}\n", nil))
		if got := errText(err); tt.want == "" && got != "" || !strings.Contains(got, tt.want) {
			t.Errorf("%s: %q, want %q", tt.stages, got, tt.want)
		}
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestNextStage(t *testing.T) {
	three := []string{"build", "review", "ship"}
	for _, tt := range []struct {
		stages             []string
		labels             string
		from, to, contains string
	}{
		{three, "x", "", "build", ""},
		{three, "x stage:build", "build", "review", ""},
		{three, "stage:review", "review", "ship", ""},
		{three, "stage:ship", "", "", "mola ticket close"},
		{three, "stage:test", "", "", "isn't in tickets.stages (build, review, ship)"},
		{three, "stage:build stage:ship", "", "", "more than one stage label (stage:build, stage:ship)"},
		{nil, "stage:build", "", "", "no stages to advance through"},
	} {
		tickets := Tickets{Stages: tt.stages}
		from, to, err := tickets.NextStage(strings.Fields(tt.labels))
		if from != tt.from || to != tt.to || (err == nil) != (tt.contains == "") || !strings.Contains(errText(err), tt.contains) {
			t.Errorf("%s: %q %q %v", tt.labels, from, to, err)
		}
	}
}

func TestRouteCantMatchEpics(t *testing.T) {
	_, err := Load(routeProject(t, "routes: [{match: {type: [task, epic]}, flow: f}]\n", map[string]string{"f": ticketFlow}))
	if got := errText(err); !strings.Contains(got, "route 1: type epic can't be routed") || !strings.Contains(got, "remove it") {
		t.Error(got)
	}
}
