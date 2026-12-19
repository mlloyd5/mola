package main

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
)

// Move a real Beads project with the installed bd (1.4.0), both by running
// bd export and from a file, in a disposable Git repository with its own
// HOME. Beads is only read. Mola no longer reads Beads, so this is the one
// test of the contract the testdata fixture stands in for.
func TestBeadsImport(t *testing.T) {
	if os.Getenv("MOLA_TEST_BEADS") != "1" {
		t.Skip("set MOLA_TEST_BEADS=1 for installed bd integration")
	}
	ticketEnv(t)
	dir := t.TempDir()
	repo := filepath.Join(dir, "work")
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(os.CopyFS(repo, os.DirFS("../../examples/tickets")))
	for k, v := range map[string]string{"HOME": dir, "XDG_CONFIG_HOME": dir, "XDG_CACHE_HOME": dir, "MOLA_PROJECTS": filepath.Join(dir, "projects.yaml"),
		"BD_DISABLE_METRICS": "1", "BD_OTEL_ENABLED": "false", "DOLT_DISABLE_EVENT_FLUSH": "1", "OTEL_SDK_DISABLED": "true"} {
		t.Setenv(k, v)
	}
	sh := func(name string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), name, args...)
		cmd.Dir = repo
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s %v: %v %s", name, args, err, stderr.String())
		}
		return strings.TrimSpace(string(out))
	}
	sh("git", "init", "-q")
	sh("git", "config", "user.name", "test")
	sh("git", "config", "user.email", "test@example.invalid")
	sh("bd", "init", "-q", "--skip-hooks", "--stealth", "-p", "demo")
	bug := sh("bd", "create", "Crash on empty input", "-t", "bug", "-p", "1", "-l", "approved", "-l", "ui", "-d", "Steps to reproduce", "--silent")
	sh("bd", "update", bug, "--append-notes", "tried the parser")
	sh("bd", "comments", "add", bug, "seen on staging too")
	sh("bd", "comments", "add", bug, "and in production")
	later := sh("bd", "create", "Follow-up", "-t", "task", "-l", "approved", "--silent")
	sh("bd", "dep", "add", later, bug)
	draft := sh("bd", "create", "Draft idea", "-t", "feature", "--silent")
	epic := sh("bd", "create", "Parser work", "-t", "epic", "--silent")
	child := sh("bd", "create", "Parser part", "-t", "task", "-l", "approved", "--parent", epic, "--silent")
	found := sh("bd", "create", "Found while fixing", "-t", "task", "-p", "3", "-l", "approved", "--silent")
	sh("bd", "dep", "add", found, bug, "--type", "discovered-from")
	sh("bd", "dep", "add", found, draft, "--type", "related")
	stuck := sh("bd", "create", "Stuck", "-t", "task", "--silent")
	sh("bd", "update", stuck, "--status", "blocked")
	claimed := sh("bd", "create", "Being fixed", "-t", "task", "-l", "approved", "--silent")
	sh("bd", "update", claimed, "--status", "in_progress", "--assignee", "mola:run-7")
	done := sh("bd", "create", "Old", "-t", "task", "--silent")
	sh("bd", "close", done)
	nextWeek := sh("bd", "create", "Next week", "-t", "task", "-l", "approved", "--defer", "+7d", "--silent")
	// A dependency on something bd export leaves out is dropped.
	sh("bd", "dep", "add", draft, "external:other:cap")

	// Until the import, the project reads as still in Beads.
	fails(t, repo, "found Beads tickets in "+filepath.Join(repo, ".beads"), "list")

	// A likely secret in any Beads text stops the import before anything is
	// written.
	leak := sh("bd", "create", "Leak", "--silent")
	token := "ghp_" + strings.Repeat("a1B2", 9)
	sh("bd", "comments", "add", leak, "the key is "+token)
	err := fails(t, repo, "ticket "+leak+": comment 1: refusing to import a likely secret", "import", "-from-beads")
	if strings.Contains(err.Error(), token) {
		t.Fatal(err)
	}
	noState(t, repo)
	sh("bd", "delete", leak, "--force")

	exported := sh("bd", "export")
	out := squash(ok(t, repo, "", "import", "-from-beads"))
	for _, s := range []string{"imported 10 tickets", "status blocked → deferred", "status deferred → open 1", "link blocks → waits_for",
		"link parent-child → parent", "link discovered-from → discovered_from", "link related ",
		"link not imported blocks external:other:cap 1", "note from comments 2", "note from notes 1", "approved and ready: 3 "} {
		if !strings.Contains(out, s) {
			t.Errorf("summary lacks %q:\n%s", s, out)
		}
	}
	if got := sh("bd", "export"); got != exported {
		t.Fatalf("the import changed Beads:\n%s\n%s", exported, got)
	}

	tk := show(t, repo, bug)
	if tk.Revision != "4" || len(tk.Notes) != 3 || !slices.Equal(tk.Labels, []string{"approved", "ui"}) {
		t.Fatalf("bug: %+v", tk)
	}
	if tk := show(t, repo, later); len(tk.Links) != 1 || tk.Links[0].Kind != "waits_for" || tk.Links[0].Other != bug {
		t.Fatalf("later: %+v", tk)
	}
	if tk := show(t, repo, claimed); tk.Status != "in_progress" || tk.Assignee != "mola:run-7" {
		t.Fatalf("claim: %+v", tk)
	}
	if tk := show(t, repo, stuck); tk.Status != "deferred" {
		t.Fatalf("blocked: %+v", tk)
	}
	if tk := show(t, repo, done); tk.Status != "closed" {
		t.Fatalf("closed: %+v", tk)
	}
	if tk := show(t, repo, nextWeek); tk.Status != "open" || tk.DeferUntil == "" {
		t.Fatalf("dated deferral: %+v", tk)
	}
	if tk := show(t, repo, child); len(tk.Links) != 1 || tk.Links[0].Kind != "parent" || tk.Links[0].Other != epic {
		t.Fatalf("child: %+v", tk)
	}

	proj, err := config.Load(repo)
	check(err)
	var routed strings.Builder
	check(cmdRoute(t.Context(), proj, []string{"-json"}, &routed))
	var rows []routeRow
	check(json.Unmarshal([]byte(routed.String()), &rows))
	got := map[string]string{}
	for _, r := range rows {
		got[r.Ticket] = r.destination()
	}
	// The draft's only blocker was external, so it no longer waits.
	want := map[string]string{bug: "→ fix", later: "waiting (plan)", draft: "unapproved (plan)", epic: "unrouted",
		child: "→ plan", found: "unrouted", nextWeek: "waiting (plan)"}
	if !maps.Equal(got, want) {
		t.Fatalf("routes:\ngot  %v\nwant %v", got, want)
	}

	// The same export from a file, on a machine without bd.
	file := filepath.Join(dir, "export.jsonl")
	check(os.WriteFile(file, []byte(exported+"\n"), 0o600))
	other := ticketProject(t, "agents: {}\n")
	t.Setenv("PATH", t.TempDir())
	if got := squash(ok(t, other, "", "import", "-from-beads", file)); !strings.Contains(got, "imported 10 tickets") {
		t.Fatal(got)
	}
	if tk := show(t, other, bug); tk.Revision != "4" || len(tk.Notes) != 3 {
		t.Fatalf("bug from a file: %+v", tk)
	}
}
