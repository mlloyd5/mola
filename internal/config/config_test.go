package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func load(t *testing.T, flow string) (*Project, error) {
	t.Helper()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "flows"), 0o755)
	os.WriteFile(filepath.Join(dir, "mola.yaml"), []byte("agents:\n  a: {harness: echo}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "flows", "f.yaml"), []byte(flow), 0o644)
	return Load(dir)
}

func TestStepOrderAndStart(t *testing.T) {
	p, err := load(t, "steps:\n  z: {shell: 'true', next: a}\n  a: {shell: 'true'}\n")
	if err != nil {
		t.Fatal(err)
	}
	fl := p.Flows["f"]
	if fl.Start != "z" || fl.Steps[1].ID != "a" || fl.Steps[0].Kind != KindShell {
		t.Fatalf("start=%s steps=%v", fl.Start, fl.Steps)
	}
}

func TestWorkspaceBackend(t *testing.T) {
	dir := t.TempDir()
	for _, backend := range []string{"git", "worktrunk", "unknown"} {
		if err := os.WriteFile(filepath.Join(dir, "mola.yaml"), []byte("settings:\n  workspace: {backend: "+backend+"}\n"), 0644); err != nil {
			t.Fatal(err)
		}
		p, err := Load(dir)
		if backend == "unknown" {
			if err == nil || !strings.Contains(err.Error(), "workspace backend") {
				t.Fatalf("unexpected error: %v", err)
			}
		} else if err != nil || p.Settings.Workspace.Backend != backend {
			t.Fatalf("load %q: %v", backend, err)
		}
	}
}

func TestDuplicateExperiment(t *testing.T) {
	const step = `{parallel: {experiment: shared, count: 1, agent: a, prompt: test, worktree: true, checkpoint: tracked, select: best, score: echo 1, verify: 'true'}}`
	_, err := load(t, "steps:\n  first: "+step+"\n  second: "+step+"\n")
	if err == nil || !strings.Contains(err.Error(), "cannot be shared") {
		t.Fatalf("expected duplicate experiment error, got %v", err)
	}
}

func TestValidationErrors(t *testing.T) {
	cases := map[string]string{
		"steps:\n  a: {shell: 'true', next: nope}\n":                           "unknown step",
		"steps:\n  a: {shell: 'true', gate: 'true'}\n":                         "exactly one",
		"steps:\n  a: {agent: missing, prompt: hi}\n":                          "unknown agent",
		"steps:\n  a: {gate: 'true', then: done}\n":                            "else is required",
		"steps:\n  a: {score: 'echo 1', goal: '~1', then: done, else: done}\n": "goal",
		"steps:\n  a: {shell: 'true', bogus: 1}\n":                             "bogus",
		"trigger: {type: cron}\nsteps:\n  a: {shell: 'true'}\n":                "schedule",
	}
	for flow, want := range cases {
		_, err := load(t, flow)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("flow %q: want error containing %q, got %v", flow, want, err)
		}
	}
}

func TestVoteFieldsAndQuorum(t *testing.T) {
	for _, c := range []struct{ step, want string }{
		{`{parallel: {count: 3, agent: a, prompt: x, select: vote, vote_fields: [effort, scope], quorum: 2}, else: done}`, ""},
		{`{parallel: {count: 3, agent: a, prompt: x, select: vote, quorum: 3}}`, ""},
		{`{parallel: {count: 3, agent: a, prompt: x, select: all, quorum: 2}}`, "only apply to select: vote"},
		{`{parallel: {count: 3, agent: a, prompt: x, vote_fields: [effort]}}`, "only apply to select: vote"},
		{`{parallel: {count: 3, agent: a, prompt: x, select: vote, quorum: 4}}`, "quorum must be between"},
		{`{parallel: {count: 3, agent: a, prompt: x, select: vote, vote_fields: [a, a]}}`, "distinct"},
		{`{parallel: {count: 3, agent: a, prompt: x, select: vote}, else: done}`, "else requires quorum"},
		{`{parallel: {count: 3, agent: a, prompt: x, select: vote, quorum: 2}, else: nowhere}`, "unknown step"},
	} {
		_, err := load(t, "steps:\n  s: "+c.step+"\n")
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: err=%v, want %q", c.step, err, c.want)
		}
	}
}
