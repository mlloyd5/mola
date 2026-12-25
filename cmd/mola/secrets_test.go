package main

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
)

func TestCommandAndDashboardErrors(t *testing.T) {
	const value = "fictional-canary-00123"
	t.Setenv("DEMO_PASSWORD", value)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "flows"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"mola.yaml": `agents:
  editor: {harness: edit, env: {TEST_TOKEN: fictional-agent-canary}}
harnesses:
  edit: {command: [sh, -c, 'cat >/dev/null; echo 2 > data']}
`,
		"flows/poll.yaml": `trigger:
  type: script
  command: 'echo "$DEMO_PASSWORD fictional-agent-canary" >&2; exit 1'
steps:
  test: {shell: 'echo ok'}
`,
		"flows/experiment.yaml": `steps:
  try:
    parallel:
      experiment: example
      agent: editor
      count: 1
      prompt: change
      worktree: true
      checkpoint: tracked
      select: best
      score: 'echo 1'
      verify: 'printf "%s %0966d %s" "$DEMO_PASSWORD" 0 "$DEMO_PASSWORD" >&2; exit 1'
`,
		"data":       "1\n",
		".gitignore": ".mola/\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(err error) {
		t.Helper()
		if err == nil || strings.Contains(err.Error(), "fictional-") || !strings.Contains(err.Error(), "[REDACTED:env DEMO_PASSWORD]") {
			t.Fatalf("expected sanitized error, got %v", err)
		}
	}
	check(run([]string{"-C", dir, "poll", "poll"}))
	p, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := dashboard{eng: &engine.Engine{Store: &store.Store{Secrets: p.Secrets()}}, width: 90, height: 12, screen: snapshot{err: errors.New(value)}}
	next, _ := m.Update(decision{message: value})
	if text := next.View().Content; strings.Contains(text, value) || strings.Count(text, "[REDACTED:env DEMO_PASSWORD]") != 2 {
		t.Fatal(text)
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "seed"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %s: %v", out, err)
		}
	}
	if err := run([]string{"-C", dir, "run", "experiment"}); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, ".mola", "mola.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	runs, err := db.ListRuns(t.Context(), "experiment", "", 1)
	if err != nil || len(runs) != 1 {
		t.Fatalf("missing experiment: %v", err)
	}
	check(run([]string{"-C", dir, "promote", runs[0].ID, "1"}))
}

func TestScanDocumentCredential(t *testing.T) {
	t.Setenv("APP_CREDENTIALS", `{"b":"fictional-canary","a":1}`)
	p, err := config.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	err = cmdScan(p.Secrets(), strings.NewReader(`note: {"a":1, "b":"fictional-canary"}`))
	if err == nil || strings.Contains(err.Error(), "fictional-canary") {
		t.Fatal("preflight did not safely reject the document", err)
	}
}

func TestScanAndValidateWarnings(t *testing.T) {
	token := "gl" + "pat-" + strings.Repeat("aB3d", 6)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "flows"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"mola.yaml":    "agents:\n  a:\n    harness: echo\n    env:\n      ACME_PASSWORD: long-literal-password\n      MODE: long-but-not-secret\n",
		"flows/f.yaml": "steps:\n  s: {shell: 'curl -H " + token + "'}\n",
		"flows/g.yaml": "steps:\n  s: {shell: 'true'}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	warnings, err := p.SecretWarnings()
	if got := strings.Join(warnings, "\n"); err != nil || got != "mola.yaml:5: env ACME_PASSWORD\nflows/f.yaml:2: gitlab-token" {
		t.Fatal(got, err)
	}
	s := p.Secrets()
	if err := cmdScan(s, strings.NewReader("ordinary text")); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"a\n" + token, "long-literal-password"} {
		if err := cmdScan(s, strings.NewReader(text)); err == nil || strings.Contains(err.Error(), text) {
			t.Fatal(err)
		}
	}
	var b bytes.Buffer
	log := slog.New(slog.NewTextHandler(&b, &slog.HandlerOptions{ReplaceAttr: redactLog(s)}))
	log.With("flow", "f").Warn("failed "+token, "error", token, "err", errors.New("x "+token), "n", 3)
	if strings.Contains(b.String(), token) || strings.Count(b.String(), "[REDACTED:gitlab-token]") != 3 || !strings.Contains(b.String(), "n=3") {
		t.Fatal(b.String())
	}
}
