package main

import (
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/ticketdb"
)

// acceptExample is a copy of examples/accept as a Git repository, with the
// example's settings or none.
func acceptExample(t *testing.T, settings bool) string {
	t.Helper()
	ticketEnv(t)
	t.Setenv("MOLA_TEST_MAIN", "1")
	dir := exampleCopy(t, "accept")
	b, err := os.ReadFile(filepath.Join(dir, "settings.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !settings {
		b = nil
	}
	ownSettings(t, string(b))
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"config", "user.name", "Demo"}, {"config", "user.email", "demo@example.invalid"},
		{"add", "."}, {"commit", "-qm", "Start"}} {
		gitIn(t, dir, args...)
	}
	return dir
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// ageTickets makes every ticket look as if nobody had touched it for a while.
func ageTickets(t *testing.T, dir string) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, ".mola", "tickets.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE tickets SET updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-3 minutes')`); err != nil {
		t.Fatal(err)
	}
}

// One bug from filing to closed, and one that waits for the owner, without a
// word from them in between.
func TestAcceptExample(t *testing.T) {
	dir := acceptExample(t, true)
	do := func(args ...string) string {
		t.Helper()
		out, err := mola(t, "", append([]string{"-C", dir}, args...)...)
		if err != nil {
			t.Fatal(args, err, out)
		}
		return out
	}
	good := ok(t, dir, "", "new", "Greet people by their whole name", "-type", "bug", "-label", "auto-ok")
	bad := ok(t, dir, "", "new", "Say something without a name", "-type", "bug", "-label", "auto-ok")
	mine := ok(t, dir, "", "new", "Not for Mola to decide", "-type", "bug")
	const closes = "flow fix: Mola closes a ticket by itself, once its work is accepted and is in the project's checkout\n"
	contains(t, do("validate"), "Your settings approve no open ticket at the moment\n", closes)
	ageTickets(t, dir)
	const two = "Your settings approve 2 tickets now, and mola serve starts them: "
	contains(t, do("validate"), two, closes)
	contains(t, do("settings"), "type bug, label auto-ok  settings.yaml", two, closes)
	contains(t, do("settings", "-json"), `"would_approve":["`, good, bad, `{"key":"autonomy.close","value":"accepted"`, closes[:len(closes)-1])
	contains(t, do("ticket", "start", good, "-dry-run"), "review of the commits since {{ .Steps.start.Output }}, by:", "accept  accept: checks tests and the ticket's own, and the review of step review")
	if tk := show(t, dir, good); tk.Revision != "1" {
		t.Fatal("looking approved it")
	}

	polled := do("poll", "fix")
	contains(t, polled, "2 runs succeeded")
	tk := show(t, dir, good)
	if tk.Status != ticketdb.StatusClosed || len(tk.Notes) != 1 || tk.Notes[0].Actor != "settings" {
		t.Fatalf("%+v", tk)
	}
	run := strings.TrimPrefix(tk.Assignee, "mola:")
	contains(t, tk.Notes[0].Text, run, gitIn(t, dir, "rev-parse", "HEAD~1")[:12])
	contains(t, do("show", run), "accepted: commit ", "check: tests · pass", "accepted, and Mola closed the ticket or moved it on")

	left := show(t, dir, bad)
	if left.Status != ticketdb.StatusInProgress || len(left.Notes) != 0 {
		t.Fatalf("%+v", left)
	}
	const why = "high finding 1: It greets nobody before it complains (greet.sh:4)"
	out := do("show", strings.TrimPrefix(left.Assignee, "mola:"))
	contains(t, out, "not accepted: commit ", "reason: "+why, "left to you: Ticket "+bad+" waits for you")
	if strings.Contains(out, `"accepted"`) {
		t.Error("the JSON is for programs:", out)
	}
	// What the README shows is what it prints.
	readme, err := os.ReadFile(filepath.Join(examplesDir, "accept", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	printed := normal(polled + out)
	for _, m := range codeBlock.FindAllStringSubmatch(string(readme), -1) {
		for line := range strings.Lines(m[2]) {
			if m[1] == "text" && !strings.Contains(printed, normal(line)) {
				t.Errorf("it doesn't print %q", line)
			}
		}
	}
	c := nativeConsole(t, dir)
	contains(t, c.refresh(), bad, "finding, not accepted", "finished; not accepted: high", why[len("high "):])
	if tk := show(t, dir, mine); tk.Status != ticketdb.StatusOpen || tk.Revision != "1" {
		t.Fatalf("%+v", tk)
	}
}

// Without autonomy settings, validate is about the files alone.
func TestValidateLeavesTheDatabaseAlone(t *testing.T) {
	for _, settings := range []bool{false, true} {
		dir := acceptExample(t, settings)
		state := filepath.Join(dir, ".mola")
		if err := errors.Join(os.MkdirAll(state, 0o755), os.WriteFile(filepath.Join(state, "mola.db"), []byte("this is no database, only text"), 0o644)); err != nil {
			t.Fatal(err)
		}
		if out, err := mola(t, "", "-C", dir, "validate"); (err != nil) != settings {
			t.Errorf("settings %t: %v %s", settings, err, out)
		}
	}
}

// Turning close on settles what was accepted before, so the owner has to see it.
func TestSettingsCountAcceptedWork(t *testing.T) {
	dir := acceptExample(t, false)
	ok(t, dir, "", "new", "Greet people by their whole name", "-type", "bug", "-label", "approved")
	if out, err := mola(t, "", "-C", dir, "poll", "fix"); err != nil {
		t.Fatal(err, out)
	}
	const line = "Mola closes 1 ticket with accepted work or moves it on"
	if out, _ := mola(t, "", "-C", dir, "settings"); strings.Contains(out, line) {
		t.Error(out)
	}
	ownSettings(t, "autonomy: {close: accepted}\n")
	for _, cmd := range []string{"settings", "validate"} {
		out, err := mola(t, "", "-C", dir, cmd)
		if err != nil {
			t.Fatal(err, out)
		}
		contains(t, out, line)
	}
}

// The same flow decides nothing for an owner without settings.
func TestAcceptExampleWithoutSettings(t *testing.T) {
	dir := acceptExample(t, false)
	id := ok(t, dir, "", "new", "Greet people by their whole name", "-type", "bug", "-label", "auto-ok")
	ageTickets(t, dir)
	out, err := mola(t, "", "-C", dir, "validate")
	if err != nil || strings.Contains(out, "Your settings") {
		t.Fatal(out, err)
	}
	contains(t, out, "flow fix: Mola checks the work and reports; every ticket waits for you (autonomy.close: never)")
	if _, err := mola(t, "", "-C", dir, "poll", "fix"); err != nil {
		t.Fatal(err)
	}
	if tk := show(t, dir, id); tk.Revision != "1" {
		t.Fatalf("%+v", tk)
	}
	ok(t, dir, "", "label", id, "approved")
	if _, err := mola(t, "", "-C", dir, "poll", "fix"); err != nil {
		t.Fatal(err)
	}
	tk := show(t, dir, id)
	if tk.Status != ticketdb.StatusInProgress || len(tk.Notes) != 0 {
		t.Fatalf("%+v", tk)
	}
	out, err = mola(t, "", "-C", dir, "show", strings.TrimPrefix(tk.Assignee, "mola:"))
	if err != nil {
		t.Fatal(err)
	}
	contains(t, out, "accepted: commit ", "left to you: Please accept the work of ticket "+id)
}

func TestPlanApplySaysWhatSettingsApprove(t *testing.T) {
	b := newPlans(t)
	ownSettings(t, "project_usd_per_day: 5\nautonomy: {approve: {type: bug}}\n")
	b.write("plans/three.md", threeTasks)
	const line = "your settings approve 1 of the plan's tickets by themselves, and mola serve starts them\n"
	for _, args := range [][]string{{"-dry-run"}, {"-yes"}} {
		out, err := mola(t, "", append([]string{"-C", b.dir, "plan", "apply", "three"}, args...)...)
		if err != nil {
			t.Fatal(out, err)
		}
		// Before the question, and again at the end.
		if n := strings.Count(out, line); n != map[string]int{"-dry-run": 1, "-yes": 2}[args[0]] {
			t.Errorf("%v says it %d times:\n%s", args, n, out)
		}
	}
	// An apply that rewrites an approved ticket is no such no: the settings
	// approve the new text.
	bug := b.ids("three")["b"]
	ok(t, b.dir, "", "label", bug, "approved")
	if out, err := mola(t, "", "-C", b.dir, "plan", "apply", "three", "-dry-run"); err != nil || strings.Contains(out, "your settings") {
		t.Fatal(out, err) // it is approved, and stays so
	}
	b.write("plans/three.md", strings.Replace(threeTasks, "b: Bug", "b: Another bug", 1))
	for _, args := range [][]string{{"-dry-run"}, {"-yes"}} {
		out, err := mola(t, "", append([]string{"-C", b.dir, "plan", "apply", "three"}, args...)...)
		if err != nil || !strings.Contains(out, "("+bug+"), which your settings approve again\n") || !strings.Contains(out, line) {
			t.Fatal(out, err)
		}
	}
	// Once the owner has said no, the settings don't say yes.
	ok(t, b.dir, "", "label", bug, "approved")
	ok(t, b.dir, "", "label", bug, "approved", "-remove")
	if out, err := mola(t, "", "-C", b.dir, "plan", "apply", "three", "-dry-run"); err != nil || strings.Contains(out, "your settings") {
		t.Fatal(out, err)
	}
}
