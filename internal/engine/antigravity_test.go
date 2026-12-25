package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The review gets agy's structured answer, and can read its copy of the file.
func TestAntigravityReviewStep(t *testing.T) {
	bin := t.TempDir()
	must(t, os.WriteFile(filepath.Join(bin, "agy"), []byte(`#!/bin/sh
printf '<%s>' "$@" >"$MOLA_RUN_DIR/args"
printf '{"status":"SUCCESS","response":"done","structured_output":{"verdict":"approve","summary":"ok","findings":[],"end_marker":"%s"}}' "$(tail -n 1 "$MOLA_REVIEW_INPUT")"
`), 0o700))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	e, fl := setupProject(t, "vendors: [google]\nagents:\n  a: {harness: antigravity, model: gemini-4-neon-high, access: read}\n",
		"steps:\n  look: {output: review, review_input: change.diff, agent: a, prompt: Look for bugs.}\n")
	dir := e.Project.Dir
	must(t, os.WriteFile(filepath.Join(dir, "change.diff"), []byte("+++ a.go\n+3"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".mola/\n"), 0o644))
	gitT(t, dir, "init", "-q")
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	runDir := filepath.Join(e.Project.Settings.StateDir, "runs", r.ID)
	args, err := os.ReadFile(filepath.Join(runDir, "args"))
	must(t, err)
	if s := string(args); !strings.Contains(s, "<--json-schema><{") || !strings.Contains(s, "<--add-dir><"+filepath.Join(runDir, "001-look.review")) || strings.Contains(s, "Reply with one JSON object") {
		t.Error(s)
	}
	reports, err := e.Store.Reports(t.Context(), r.ID, "")
	must(t, err)
	if len(reports) != 1 || !reports[0].Complete {
		t.Errorf("%+v", reports)
	}
}

func TestAntigravityReviewer(t *testing.T) {
	bin := t.TempDir()
	answer := filepath.Join(bin, "answer")
	must(t, os.WriteFile(filepath.Join(bin, "agy"), []byte("#!/bin/sh\necho \"$2\" >\"$MOLA_RUN_DIR/prompt\"\ncat '"+answer+"'\n"), 0o700))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	e, fl := setupProject(t, "vendors: [google]\nprices: {gemini-4-neon-high: {in: 3, out: 15}}\nagents:\n  a: {harness: antigravity, model: gemini-4-neon-high, access: read}\n", oneCall)
	dir := e.Project.Dir
	must(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".mola/\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("Use tabs.\n"), 0o644))
	gitT(t, dir, "init", "-q")
	gitT(t, dir, "add", ".")
	gitT(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "init")

	const usage = `"usage":{"input_tokens":1000000,"output_tokens":0,"cache_read_tokens":0,"total_tokens":1000000}`
	must(t, os.WriteFile(answer, []byte(`{"conversation_id":"c1","status":"SUCCESS","response":"Fine.","num_turns":2,`+usage+`}`), 0o600))
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	if c := onlyCall(t, e, r.ID); c.Outcome != "ok" || c.SessionID != "c1" || c.Turns != 0 || !c.Known || !c.Estimated || c.Cost != 3 {
		t.Errorf("%+v", c)
	}
	prompt, err := os.ReadFile(filepath.Join(e.Project.Settings.StateDir, "runs", r.ID, "prompt"))
	if err != nil || !strings.Contains(string(prompt), "Use tabs.") {
		t.Errorf("%s %v", prompt, err)
	}

	// Exit 0 and SUCCESS, but it refused a tool.
	must(t, os.WriteFile(answer, []byte(`{"status":"SUCCESS","response":"Fine.","denied_actions":[{"action":"command","display_name":"RunCommand"}],`+usage+`}`), 0o600))
	r, _ = runFlow(t, e, fl, nil)
	if c := onlyCall(t, e, r.ID); c.Outcome != "denied" || len(c.Denials) != 1 || !c.Known {
		t.Errorf("%+v", c)
	}

	// The project's own agy folder: nothing runs, and nothing was spent.
	must(t, os.Mkdir(filepath.Join(dir, ".agents"), 0o700))
	r, _ = runFlow(t, e, fl, nil)
	if c := onlyCall(t, e, r.ID); c.Outcome != "error" || !strings.Contains(c.Detail, ".agents without asking") || !c.Known || c.Cost != 0 {
		t.Errorf("%+v", c)
	}
	if _, err := os.Stat(filepath.Join(e.Project.Settings.StateDir, "runs", r.ID, "prompt")); err == nil {
		t.Error("agy was started")
	}
}
