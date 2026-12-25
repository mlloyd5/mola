package engine

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/store"
)

const agentSecret = "agent-value-0123456789"

// assertNotSaved reads the raw bytes of everything Mola wrote, including the
// SQLite write-ahead log. Worktrees belong to the workers.
func assertNotSaved(t *testing.T, dir string, values ...string) {
	t.Helper()
	files := 0
	must(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "worktrees" {
				return filepath.SkipDir
			}
			return nil
		}
		files++
		b, err := os.ReadFile(path)
		for _, v := range values {
			if strings.Contains(string(b), v) {
				t.Errorf("%s contains %q", path, v)
			}
		}
		return err
	}))
	if files < 3 {
		t.Fatalf("only checked %d files", files)
	}
}

func TestSecretsAreNotSaved(t *testing.T) {
	token := "gh" + "p_" + strings.Repeat("aB3d", 9)
	e, fl := setupProject(t, `
agents:
  leaky: {harness: leaky, env: {ACME_TOKEN: `+agentSecret+`}}
  judge: {harness: judge}
  broken: {harness: broken, env: {ACME_TOKEN: `+agentSecret+`}}
harnesses:
  leaky: {command: [sh, -c, 'cat; printf " $ACME_TOKEN"']}
  judge: {command: [sh, -c, 'cat >/dev/null; echo "{\"winner\": 0, \"reason\": \"`+token+`\"}"']}
  broken:
    command:
      - sh
      - -c
      # The 2000 byte cut lands inside the value.
      - 'printf "$ACME_TOKEN" >&2; head -c 1990 /dev/zero | tr "\0" x >&2; exit 3'
`, `
steps:
  ask: {agent: leaky, prompt: '{{ .Event.key }}', next: check}
  check:
    # Later steps still receive the real value; only saved copies change.
    gate: test '{{ .Steps.ask.Output }}' = '`+token+` `+agentSecret+`' && ! grep -q '`+token+`' "$MOLA_LAST_OUTPUT_FILE" "$MOLA_EVENT_FILE"
    then: pick
    else: fail
  pick:
    parallel: {count: 2, agent: leaky, prompt: '{{ .Event.key }}', select: judge, judge: judge}
    next: break
  break: {agent: broken, prompt: x}
`)
	e.Store.Secrets = e.Project.Secrets()
	r, steps := runFlow(t, e, fl, map[string]any{"key": token, "nested": []any{map[string]any{"k": token}}})
	if r.Status != store.StatusFailed || len(steps) != 4 || !strings.Contains(r.Error, "broken") && !strings.Contains(r.Error, "exited 3") {
		t.Fatalf("status=%s err=%s steps=%d", r.Status, r.Error, len(steps))
	}
	if steps[0].Output != "[REDACTED:github-token] [REDACTED:env ACME_TOKEN]" || !strings.Contains(steps[2].Judgment, "[REDACTED:github-token]") {
		t.Fatalf("output %q judgment %q", steps[0].Output, steps[2].Judgment)
	}
	must(t, e.Store.Enqueue(t.Context(), "f", "", "next", []event.Event{{ID: "queued", Data: map[string]any{"key": token}}}))
	// The tail of a value is as sensitive as the whole.
	assertNotSaved(t, e.Project.Settings.StateDir, token, agentSecret, agentSecret[len(agentSecret)-8:])
}

func TestStructuredSecretsOnDisk(t *testing.T) {
	const number = "123456789012345"
	t.Setenv("DEMO_NUMERIC_TOKEN", number)
	key := strings.Repeat("aB3d", 10)
	e, fl := setup(t, `
steps:
  compete:
    parallel:
      count: 2
      agent: dry
      prompt: '{"id":`+number+`,"nested":{"aws_secret_access_key":"{{ .Event.nested.aws_secret_access_key }}"}}'
      select: best
      score: 'echo 1'
    output: json
    next: consume
  consume:
    shell: 'test "{{ .Steps.compete.JSON.nested.aws_secret_access_key }}" = "`+key+`" && cat "$MOLA_LAST_OUTPUT_FILE"'
`)
	e.Store.Secrets = e.Project.Secrets()
	data := map[string]any{"nested": map[string]any{"aws_secret_access_key": key}}
	r, steps := runFlow(t, e, fl, data)
	wantSucceeded(t, r)
	must(t, e.Store.Enqueue(t.Context(), "f", "", "next", []event.Event{{ID: "queued", Data: data}}))
	claim, err := e.Store.Claim(t.Context(), "f")
	must(t, err)
	if claim == nil || claim.Event.Data["nested"].(map[string]any)["aws_secret_access_key"] != "[REDACTED:aws-secret-key]" {
		t.Fatal("lost or unredacted queued field")
	}
	check := func(text string) {
		t.Helper()
		if !json.Valid([]byte(text)) || !strings.Contains(text, "[REDACTED:env DEMO_NUMERIC_TOKEN]") || !strings.Contains(text, "[REDACTED:aws-secret-key]") {
			t.Fatalf("invalid saved output: %q", text)
		}
	}
	check(steps[0].Output)
	check(steps[1].Output)
	cs, err := e.Store.RunCandidates(t.Context(), r.ID)
	must(t, err)
	if len(cs) != 2 {
		t.Fatal("missing candidates")
	}
	for _, c := range cs {
		check(c.Output)
	}
	for _, file := range []string{"001-compete.out", "001-compete-b0.out", "001-compete-b1.out"} {
		b, err := os.ReadFile(filepath.Join(e.Project.Settings.StateDir, "runs", r.ID, file))
		must(t, err)
		check(string(b))
	}
	assertNotSaved(t, e.Project.Settings.StateDir, key, number)
}

func TestWholeCredentialEventRefused(t *testing.T) {
	t.Setenv("APP_CREDENTIALS", `{"z":"fictional-canary", "a":1}`)
	e, fl := setup(t, `
steps:
  test: {shell: 'echo unexpected'}
`)
	e.Store.Secrets = e.Project.Secrets()
	r, err := e.Run(t.Context(), fl, event.Event{ID: "sensitive", Data: map[string]any{"a": 1, "z": "fictional-canary"}})
	if r != nil || err == nil || !strings.Contains(err.Error(), "entire payload") || strings.Contains(err.Error(), "fictional-canary") {
		t.Fatal("whole credential was not safely rejected", err)
	}
	runs, err := e.Store.ListRuns(t.Context(), fl.Name, "", 1)
	must(t, err)
	if len(runs) != 0 {
		t.Fatal("started a run with no usable payload")
	}
}

func TestCredentialArrayPreservesRunProfile(t *testing.T) {
	t.Setenv("APP_CREDENTIALS", `[ "fictional-canary" ]`)
	e, fl := setup(t, `
steps:
  test: {shell: 'echo ok'}
`)
	e.Store.Secrets = e.Project.Secrets()
	fl.Constraints = []string{"fictional-canary"}
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	stored, err := e.Store.LookupRun(t.Context(), r.ID)
	must(t, err)
	if got := stored.Profile.Constraints; len(got) != 1 || got[0] != "[REDACTED:env APP_CREDENTIALS]" {
		t.Fatal("lost run profile shape")
	}
	assertNotSaved(t, e.Project.Settings.StateDir, "fictional-canary")
}

func TestSecretPatchRefused(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	repo := t.TempDir()
	gitT(t, repo, "init", "-q")
	must(t, os.WriteFile(filepath.Join(repo, "data"), []byte("base\n"), 0644))
	must(t, os.WriteFile(filepath.Join(repo, "app.conf"), []byte("base\n"), 0644))
	gitT(t, repo, "add", ".")
	gitT(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "initial")
	project := `
agents:
  writer: {harness: script, env: {ACME_TOKEN: ` + agentSecret + `}}
harnesses:
  script:
    command: [sh, -c, 'cat >/dev/null; echo edited > data; if test "$MOLA_BRANCH_INDEX" = 0; then echo "key=$ACME_TOKEN" > app.conf; fi']
`
	flow := `
steps:
  compete:
    parallel:
      count: 2
      worktree: true
      checkpoint: tracked
      workdir: ` + repo + `
      agent: writer
      prompt: edit
      select: best
      score: 'echo 1'
`
	e, fl := setupProject(t, project, flow)
	e.Store.Secrets = e.Project.Secrets()
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	cs, err := e.Store.RunCandidates(t.Context(), r.ID)
	must(t, err)
	if len(cs) != 2 || cs[0].Patch != "" || cs[0].Score != nil || !strings.Contains(cs[0].Error, "env ACME_TOKEN in a/app.conf b/app.conf") || !cs[1].Winner || cs[1].Patch == "" {
		t.Fatalf("candidates: %+v", cs)
	}
	assertNotSaved(t, e.Project.Settings.StateDir, agentSecret)

	// Declared fixtures stay usable.
	e, fl = setupProject(t, project+"settings: {secrets: {allow: ["+agentSecret+"]}}\n", flow)
	e.Store.Secrets = e.Project.Secrets()
	r, _ = runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	cs, err = e.Store.RunCandidates(t.Context(), r.ID)
	must(t, err)
	if cs[0].Patch == "" || cs[0].Error != "" {
		t.Fatalf("allowed value refused: %+v", cs[0])
	}
}
