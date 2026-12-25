package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
)

// codexProject is a Git project whose codex saves its prompt and arguments in
// the run directory, runs script in the workdir and uses a million tokens each
// way.
func codexProject(t *testing.T, settings, agent, script, flow string) (*Engine, *config.Flow) {
	t.Helper()
	bin := t.TempDir()
	must(t, os.WriteFile(filepath.Join(bin, "codex"), []byte(`#!/bin/sh
cat >"$MOLA_RUN_DIR/prompt"
echo "$*" >"$MOLA_RUN_DIR/args"
echo done >"$3"
`+script+`
echo '{"type":"thread.started","thread_id":"t1"}'
echo '{"type":"turn.started"}'
echo '{"type":"turn.completed","usage":{"input_tokens":1000000,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":1000000,"reasoning_output_tokens":0}}'
`), 0o700))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	e, fl := setupProject(t, "vendors: [openai]\n"+settings+"agents:\n  a: {harness: codex, model: gpt-x, "+agent+"}\n", flow)
	dir := e.Project.Dir
	for name, text := range map[string]string{".gitignore": ".mola/\n", "main.go": "m\n", "AGENTS.md": "Use tabs.\n"} {
		must(t, os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644))
	}
	gitT(t, dir, "init", "-q")
	gitT(t, dir, "config", "user.name", "t")
	gitT(t, dir, "config", "user.email", "t@example.invalid")
	gitT(t, dir, "add", ".")
	gitT(t, dir, "commit", "-qm", "init")
	return e, fl
}

func TestCodexReaderIsCheckedAndGuidedOnce(t *testing.T) {
	e, fl := codexProject(t, "", "access: read", "echo x >>main.go", oneCall)
	r, _ := runFlow(t, e, fl, nil)
	if c := onlyCall(t, e, r.ID); c.Outcome != "violation" || !strings.Contains(c.Detail, "main.go") {
		t.Fatalf("%+v", c)
	}
	run := filepath.Join(e.Project.Settings.StateDir, "runs", r.ID)
	prompt, err := os.ReadFile(filepath.Join(run, "prompt"))
	must(t, err)
	args, err := os.ReadFile(filepath.Join(run, "args"))
	must(t, err)
	// Mola adds the committed AGENTS.md, so Codex is told not to.
	if strings.Count(string(prompt), "Use tabs.") != 1 || !strings.Contains(string(args), "project_doc_max_bytes=0") {
		t.Fatalf("%s\n%s", prompt, args)
	}
	if !strings.Contains(string(args), "--sandbox read-only") || strings.Contains(string(args), "--skip-git-repo-check") {
		t.Fatalf("%s", args)
	}
}
