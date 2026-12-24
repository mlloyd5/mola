package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadWith(t *testing.T, molaYAML, flow string) (*Project, error) {
	t.Helper()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "flows"), 0o755)
	os.WriteFile(filepath.Join(dir, "mola.yaml"), []byte(molaYAML), 0o644)
	os.WriteFile(filepath.Join(dir, "flows", "f.yaml"), []byte(flow), 0o644)
	return Load(dir)
}

const repoAgents = `
repos:
  lib: ../shared-lib
  sdk: {path: /src/sdk, write: true}
agents:
  a: {harness: echo}
  writer: {harness: echo, repos: [sdk]}
  reader: {harness: echo, repos: [lib]}
`

func TestRepoDeclarations(t *testing.T) {
	p, err := loadWith(t, repoAgents, "steps:\n  s: {agent: reader, prompt: hi, repos: [sdk]}\n")
	if err != nil {
		t.Fatal(err)
	}
	lib := p.Repos["lib"]
	if lib.Write || lib.Path != filepath.Join(filepath.Dir(p.Dir), "shared-lib") {
		t.Fatalf("lib: %+v", lib)
	}
	if sdk := p.Repos["sdk"]; !sdk.Write || sdk.Path != "/src/sdk" {
		t.Fatalf("sdk: %+v", sdk)
	}
	if RepoEnv("sdk") != "MOLA_REPO_SDK" {
		t.Fatal(RepoEnv("sdk"))
	}
}

func TestRepoValidation(t *testing.T) {
	cases := map[string][2]string{
		"bad name":        {"repos: {my-lib: /x}\n", "steps:\n  s: {shell: 'true'}\n"},
		"empty path":      {"repos: {lib: {write: true}}\n", "steps:\n  s: {shell: 'true'}\n"},
		"template path":   {"repos: {lib: '{{ .Event.x }}'}\n", "steps:\n  s: {shell: 'true'}\n"},
		"unknown field":   {"repos: {lib: {path: /x, mode: rw}}\n", "steps:\n  s: {shell: 'true'}\n"},
		"env clash":       {"repos: {lib: /x, LIB: /y}\n", "steps:\n  s: {shell: 'true'}\n"},
		"unknown on step": {repoAgents, "steps:\n  s: {agent: a, prompt: hi, repos: [nope]}\n"},
		"twice":           {repoAgents, "steps:\n  s: {agent: a, prompt: hi, repos: [lib, lib]}\n"},
		"shell step":      {repoAgents, "steps:\n  s: {shell: 'true', repos: [lib]}\n"},
		"unknown agent":   {repoAgents + "  bad: {harness: echo, repos: [nope]}\n", "steps:\n  s: {shell: 'true'}\n"},
		"pool":            {repoAgents + "  pool: {pool: [a], repos: [lib]}\n", "steps:\n  s: {shell: 'true'}\n"},
		"unlisted write":  {repoAgents, "steps:\n  s: {parallel: {count: 2, agent: writer, prompt: hi, worktree: true}}\n"},
		"pool write":      {repoAgents + "  pool: {pool: [a, writer]}\n", "steps:\n  s: {parallel: {count: 2, agent: pool, prompt: hi, worktree: true}}\n"},
		"lock":            {"repos: {lock: /x}\n", "steps:\n  s: {shell: 'true'}\n"},
		"lock case":       {"repos: {Lock: /x}\n", "steps:\n  s: {shell: 'true'}\n"},
		"verify":          {repoAgents, "steps:\n  s: {parallel: {count: 2, agent: a, prompt: hi, worktree: true, checkpoint: tracked, select: best, score: 'true', experiment: x, verify: 'test -n \"$MOLA_REPO_LIB\"'}}\n"},
		"checkpoint":      {repoAgents, "steps:\n  s: {parallel: {count: 2, agent: a, prompt: hi, worktree: true, checkpoint: tracked, repos: [sdk]}}\n"},
	}
	want := map[string]string{
		"bad name": "names must start", "empty path": "literal directory", "template path": "literal directory",
		"unknown field": "mode", "env clash": "MOLA_REPO_LIB", "unknown on step": `unknown repo "nope"`,
		"twice": "listed twice", "shell step": "only apply to prompt steps", "unknown agent": "agent bad: unknown repo",
		"pool": "pool cannot set", "unlisted write": "list it in parallel.repos", "pool write": "list it in parallel.repos",
		"checkpoint": "not supported here yet", "lock": "Git reserves", "lock case": "Git reserves",
		"verify": "verify does not receive MOLA_REPO_",
	}
	for name, c := range cases {
		_, err := loadWith(t, c[0], c[1])
		if err == nil || !strings.Contains(err.Error(), want[name]) {
			t.Errorf("%s: want error containing %q, got %v", name, want[name], err)
		}
	}
	// A read-only repo needs no worktree, and a listed writable one is fine.
	for _, flow := range []string{
		"steps:\n  s: {parallel: {count: 2, agent: reader, prompt: hi, worktree: true}}\n",
		"steps:\n  s: {parallel: {count: 2, agent: writer, prompt: hi, worktree: true, repos: [sdk]}}\n",
		"steps:\n  s: {parallel: {count: 2, agent: writer, prompt: hi}}\n",
	} {
		if _, err := loadWith(t, repoAgents, flow); err != nil {
			t.Errorf("%q: %v", flow, err)
		}
	}
}

func TestRepoHomeDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	p, err := loadWith(t, "repos: {home: '~', sdk: ~/sdk}\n", "steps:\n  s: {shell: 'true'}\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Repos["home"].Path; got != home {
		t.Errorf("~: %s", got)
	}
	if got := p.Repos["sdk"].Path; got != filepath.Join(home, "sdk") {
		t.Errorf("~/sdk: %s", got)
	}
}

// Branches would share a writable repo's original through a read-only repo
// that covers the same files.
func TestReadOnlyRepoOverlapsWritable(t *testing.T) {
	src := t.TempDir()
	sdk, link := filepath.Join(src, "sdk"), filepath.Join(t.TempDir(), "link")
	if err := os.MkdirAll(filepath.Join(sdk, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sdk, link); err != nil {
		t.Fatal(err)
	}
	const parallel = "steps:\n  s: {parallel: {count: 2, agent: a, prompt: hi, worktree: true, repos: [sdk, other]}}\n"
	load := func(other, flow string) error {
		_, err := loadWith(t, "repos:\n  sdk: {path: "+sdk+", write: true}\n  other: "+other+"\nagents:\n  a: {harness: echo}\n  r: {harness: echo, repos: [other]}\n", flow)
		return err
	}
	for _, other := range []string{sdk, src, filepath.Join(sdk, "docs"), link} {
		if err := load(other, parallel); err == nil || !strings.Contains(err.Error(), "overlaps writable repo sdk") {
			t.Errorf("%s: %v", other, err)
		}
	}
	if err := load(sdk, "steps:\n  s: {parallel: {count: 2, agent: r, prompt: hi, worktree: true, repos: [sdk]}}\n"); err == nil {
		t.Error("accepted an overlap through the agent's repos")
	}
	for other, flow := range map[string]string{
		sdk + "-docs": parallel, // shares only a name prefix
		src:           "steps:\n  s: {agent: a, prompt: hi, repos: [sdk, other]}\n",
	} {
		if err := load(other, flow); err != nil {
			t.Errorf("%s: %v", other, err)
		}
	}
}
