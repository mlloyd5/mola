package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
)

// reviewed runs the example from a copy and returns it with its run's ID.
func reviewed(t *testing.T) (dir, run string) {
	t.Helper()
	ticketEnv(t)
	t.Setenv("MOLA_TEST_MAIN", "1")
	dir = filepath.Join(t.TempDir(), "work")
	if err := os.CopyFS(dir, os.DirFS("../../examples/review")); err != nil {
		t.Fatal(err)
	}
	// Running the example in place leaves the reader's own runs there.
	if err := os.RemoveAll(filepath.Join(dir, ".mola")); err != nil {
		t.Fatal(err)
	}
	finding(t, dir, "validate")
	out, err := mola(t, "", "-C", dir, "run", "review")
	if err != nil {
		t.Fatal(err, out)
	}
	return dir, strings.Fields(out)[0]
}

func TestReviewExample(t *testing.T) {
	dir, run := reviewed(t)
	list := decode[[]store.Finding](t, finding(t, dir, "findings", "-run", run[:12], "-json"))
	var got []string
	for _, f := range list {
		got = append(got, f.Agent+" "+f.Location()+" "+f.Status)
	}
	want := "correctness share.sh:6 reproduced, skeptic share.sh:5-6 reproduced, skeptic share.sh:6 candidate, skeptic share.sh:40-42 invalid"
	if strings.Join(got, ", ") != want {
		t.Fatalf("got  %s\nwant %s", strings.Join(got, ", "), want)
	}
	if list[0].Group != 1 || list[1].Group != 1 || list[3].Group != 4 {
		t.Error("groups:", list)
	}
	show := finding(t, dir, "finding", "show", "3")
	for _, part := range []string{"One person pays nothing", "candidate", "1 (b0 correctness, reproduced)", "Written by a model", "not reproduced (exit 0) by run " + run} {
		if !strings.Contains(show, part) {
			t.Errorf("show lacks %q:\n%s", part, show)
		}
	}
	runs := finding(t, dir, "show", run)
	for _, part := range []string{"review: b1 security · approve · 0 findings", "finding 4: low · invalid · share.sh:40-42"} {
		if !strings.Contains(runs, part) {
			t.Errorf("mola show lacks %q:\n%s", part, runs)
		}
	}
	if strings.Contains(runs, `"verdict"`) {
		t.Error("mola show prints the JSON as well")
	}
	if out := finding(t, dir, "memory", "search", "remainder"); !strings.Contains(out, "finding: 1 of 1") {
		t.Error("memory search:", out)
	}

	// A reviewer that says something else fails the run, and is named.
	script := filepath.Join(dir, "scripts", "reviewer.sh")
	b, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte(strings.Replace(string(b), "verdict=approve findings=", "echo LGTM; exit", 1)), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := mola(t, "", "-C", dir, "run", "review"); err == nil || !strings.Contains(err.Error(), "1 of 3 reviews are incomplete") {
		t.Fatal(err, out)
	}
	last := decode[[]store.Finding](t, finding(t, dir, "findings", "-n", "1", "-json"))[0]
	if out := finding(t, dir, "show", last.RunID); !strings.Contains(out, "review: b1 security · incomplete, so it says nothing about the code") {
		t.Error(out)
	}
}

// finding runs a command that must succeed.
func finding(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := mola(t, "", append([]string{"-C", dir}, args...)...)
	if err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return out
}

func TestReviewReadmeAgentsAreValid(t *testing.T) {
	b, err := os.ReadFile("../../examples/review/README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, yaml, _ := strings.Cut(string(b), "```yaml\n")
	yaml, _, _ = strings.Cut(yaml, "```")
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../examples/review")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mola.yaml"), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if w := p.ReviewWarnings(); len(w) > 0 {
		t.Error(w)
	}
}

func TestFindingCommands(t *testing.T) {
	dir, run := reviewed(t)
	fails := func(code int, want string, args ...string) {
		t.Helper()
		out, err := mola(t, "", append([]string{"-C", dir}, args...)...)
		if err == nil || !strings.Contains(err.Error(), want) || exitCode(err) != code {
			t.Errorf("%v: %v (exit %d) %s, want %d and %q", args, err, exitCode(err), out, code, want)
		}
	}
	status := func(id, want string) {
		t.Helper()
		if f := decode[store.Finding](t, finding(t, dir, "finding", "show", id, "-json")); f.Status != want {
			t.Errorf("finding %s is %s, want %s", id, f.Status, want)
		}
	}
	fails(1, "usage", "finding", "reproduce", "3")
	fails(1, "no finding 99", "finding", "show", "99")
	fails(1, "not the number", "finding", "show", "x")
	fails(1, "unknown status", "findings", "-status", "open")
	fails(1, "unknown command", "finding", "refute", "3")
	fails(1, "not reproduced (exit 0)", "finding", "reproduce", "3", "-run", "true")
	fails(2, "broke (exit 7)", "finding", "reproduce", "3", "-run", "echo oops; exit 7")
	fails(2, "timed out", "finding", "reproduce", "3", "-timeout", "50ms", "-run", "sleep 5")
	t.Setenv("MY_API_TOKEN", "hunter2hunter2hunter2")
	fails(2, "broke", "finding", "reproduce", "3", "-run", "echo hunter2hunter2hunter2 && exit 3")
	status("3", store.FindingCandidate)
	if show := finding(t, dir, "finding", "show", "3"); strings.Contains(show, "hunter2") || strings.Count(show, "\ncommand ") != 5 {
		t.Error(show)
	}

	// Inside a run: evidence yes, decisions no.
	t.Setenv("MOLA_RUN_ID", run)
	t.Setenv("MOLA_PROJECT", dir)
	fails(1, "for the operator", "finding", "confirm", "3")
	fails(1, "for the operator", "finding", "dismiss", "3")
	if out, err := mola(t, "", "finding", "reproduce", "3", "-run", "exit 1"); err != nil || !strings.Contains(out, "reproduced (exit 1)") {
		t.Error("a run reproduces it through MOLA_PROJECT:", out, err)
	}
	status("3", store.FindingReproduced)
	// With memory off, a run sees only its own.
	t.Setenv("MOLA_MEMORY", "off")
	finding(t, dir, "finding", "show", "3")
	t.Setenv("MOLA_RUN_ID", "another")
	fails(1, "memory is off", "finding", "show", "3")
	fails(1, "memory is off", "findings", "-run", run)
	t.Setenv("MOLA_MEMORY", "")
	finding(t, dir, "finding", "show", "3")
	t.Setenv("MOLA_RUN_ID", "")

	if out := finding(t, dir, "finding", "dismiss", "3", "-reason", "it is\x1b[2J wrong"); out != "finding 3 is dismissed\n" {
		t.Errorf("%q", out)
	}
	if show := finding(t, dir, "finding", "show", "3"); !strings.Contains(show, "reason    it is") || strings.Contains(show, "\x1b") {
		t.Errorf("%q", show)
	}
	finding(t, dir, "finding", "reproduce", "3", "-run", "exit 1")
	status("3", store.FindingDismissed)
	finding(t, dir, "finding", "confirm", "1")
	status("1", store.FindingConfirmed)
	if out := finding(t, dir, "findings", "-status", "confirmed"); strings.Count(out, "\n") != 2 {
		t.Error(out)
	}
}

func TestFindingsWithoutRuns(t *testing.T) {
	ticketEnv(t)
	dir := ticketProject(t, "{}\n")
	if out := finding(t, dir, "findings"); out != "no findings\n" {
		t.Error(out)
	}
	if out := finding(t, dir, "findings", "-json"); out != "[]\n" {
		t.Error(out)
	}
	if _, err := os.Stat(filepath.Join(dir, ".mola", "mola.db")); !errors.Is(err, os.ErrNotExist) {
		t.Error("reading findings created mola.db")
	}
}
