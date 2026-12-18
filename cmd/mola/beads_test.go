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
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
)

// Exercise real embedded Beads only in a disposable Git repo. Two workers
// share one ready snapshot; only the guarded update may start work.
func TestBeadsClaim(t *testing.T) {
	if os.Getenv("MOLA_TEST_BEADS") != "1" {
		t.Skip("set MOLA_TEST_BEADS=1 for installed bd integration")
	}
	dir := t.TempDir()
	script, err := filepath.Abs("../../examples/beads/scripts/beads.sh")
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(dir, "work")
	if err = os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	command := func(name string, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(t.Context(), name, args...)
		cmd.Dir = repo
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "XDG_CONFIG_HOME=" + dir, "XDG_CACHE_HOME=" + dir, "BD_DISABLE_METRICS=1", "BD_OTEL_ENABLED=false", "DOLT_DISABLE_EVENT_FLUSH=1", "OTEL_SDK_DISABLED=true", "MOLA_EVENT_FILE=" + filepath.Join(dir, "event.json")}
		return cmd
	}
	run := func(name string, args ...string) string {
		t.Helper()
		cmd := command(name, args...)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s %v: %v %s", name, args, err, stderr.String())
		}
		return strings.TrimSpace(string(out))
	}
	run("git", "init", "-q")
	run("git", "config", "user.name", "test")
	run("git", "config", "user.email", "test@example.invalid")
	run("bd", "init", "-q", "--skip-hooks", "--stealth", "-p", "demo")
	id := run("bd", "create", "check", "--silent")
	other := run("bd", "create", "dependent", "--silent")
	run("bd", "dep", "add", other, id)
	save := func(v string) {
		if err := os.WriteFile(filepath.Join(dir, "event.json"), []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ready := func() string { return run("bd", "ready", "--unassigned", "--limit", "0", "--json") }
	// The same fields that a ticket trigger puts in its event.
	packet := func() string {
		var rows []struct{ Revision string }
		if err := json.Unmarshal([]byte(run("bd", "show", id, "--json")), &rows); err != nil || len(rows) != 1 {
			t.Fatal(rows, err)
		}
		b, _ := json.Marshal(map[string]string{"issue": id, "revision": rows[0].Revision})
		return string(b)
	}
	save(packet())
	results := make(chan string, 2)
	for _, owner := range []string{"a", "b"} {
		go func() {
			cmd := command("sh", script, "claim")
			cmd.Env = append(cmd.Env, "MOLA_RUN_ID="+owner)
			if err := cmd.Run(); err != nil {
				results <- ""
			} else {
				results <- owner
			}
		}()
	}
	owner := <-results + <-results
	if len(owner) != 1 {
		t.Fatal("expected exactly one owner, got", owner)
	}
	if out := ready(); strings.Contains(out, other) || strings.Contains(out, id) {
		t.Fatal("claimed or blocked task offered", out)
	}
	resolve := func(who, action string) *exec.Cmd {
		packet, _ := json.Marshal(map[string]string{"issue": id, "run": who, "action": action})
		save(string(packet))
		cmd := command("sh", script, "resolve")
		cmd.Env = append(cmd.Env, "MOLA_RUN_ID=operator")
		return cmd
	}
	if resolve("wrong", "release").Run() == nil {
		t.Fatal("released another worker's claim")
	}
	if out, err := resolve(owner, "release").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	save(packet())
	cmd := command("sh", script, "claim")
	cmd.Env = append(cmd.Env, "MOLA_RUN_ID=c")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	if out, err := resolve("c", "complete").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	if out := ready(); !strings.Contains(out, other) {
		t.Fatal("dependent not released", out)
	}
}

// Drive the example project from approval to release with real Beads.
func TestBeadsRouting(t *testing.T) {
	if os.Getenv("MOLA_TEST_BEADS") != "1" {
		t.Skip("set MOLA_TEST_BEADS=1 for installed bd integration")
	}
	dir := t.TempDir()
	repo := filepath.Join(dir, "work")
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(os.CopyFS(repo, os.DirFS("../../examples/beads")))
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
	// A label can change where a ticket goes without changing its text.
	cfg := filepath.Join(repo, "mola.yaml")
	data, err := os.ReadFile(cfg)
	check(err)
	check(os.WriteFile(cfg, []byte(strings.Replace(string(data), "routes:\n", "routes:\n  - match: {labels: urgent}\n    flow: fix\n", 1)), 0o600))
	sh("git", "init", "-q")
	sh("git", "config", "user.name", "test")
	sh("git", "config", "user.email", "test@example.invalid")
	sh("bd", "init", "-q", "--skip-hooks", "--stealth", "-p", "demo")
	bug := sh("bd", "create", "Crash on empty input", "-t", "bug", "-p", "1", "-l", "approved", "--silent")
	later := sh("bd", "create", "Follow-up", "-t", "task", "-l", "approved", "--silent")
	sh("bd", "dep", "add", later, bug)
	draft := sh("bd", "create", "Draft idea", "-t", "feature", "--silent")
	chore := sh("bd", "create", "Tidy", "-t", "chore", "-l", "approved", "--silent")

	proj, err := config.Load(repo)
	check(err)
	routes := func() map[string]string {
		t.Helper()
		var out strings.Builder
		check(cmdRoute(t.Context(), proj, []string{"-json"}, &out))
		var rows []routeRow
		check(json.Unmarshal([]byte(out.String()), &rows))
		got := map[string]string{}
		for _, r := range rows {
			got[r.Ticket] = r.destination()
		}
		return got
	}
	want := map[string]string{bug: "→ fix", later: "waiting (plan)", draft: "unapproved (plan)", chore: "unrouted"}
	if got := routes(); !maps.Equal(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	if _, err := os.Stat(filepath.Join(repo, ".mola")); !os.IsNotExist(err) {
		t.Fatal("the dry run created state", err)
	}

	check(run([]string{"-C", repo, "poll", "plan"}))
	check(run([]string{"-C", repo, "poll", "fix"}))
	var rows []struct {
		Status, Assignee, Notes string
		Labels                  []string
	}
	show := func(id string) {
		t.Helper()
		rows = nil
		check(json.Unmarshal([]byte(sh("bd", "show", id, "--json")), &rows))
	}
	show(bug)
	owner, ok := strings.CutPrefix(rows[0].Assignee, "mola:")
	if !ok || rows[0].Status != "in_progress" || !strings.Contains(rows[0].Notes, owner) {
		t.Fatalf("bug not claimed and noted: %+v", rows)
	}
	for _, id := range []string{later, draft, chore} {
		if show(id); rows[0].Assignee != "" || rows[0].Status != "open" {
			t.Fatalf("%s should be untouched: %+v", id, rows)
		}
	}

	// Releasing offers the bug again; completing it unblocks the follow-up.
	resolve := func(action string) {
		t.Helper()
		check(run([]string{"-C", repo, "run", "resolve", "-set", "issue=" + bug, "-set", "run=" + owner, "-set", "action=" + action}))
	}
	resolve("release")
	if got := routes()[bug]; got != "→ fix" {
		t.Fatal("released bug:", got)
	}
	check(run([]string{"-C", repo, "poll", "fix"}))
	show(bug)
	owner, _ = strings.CutPrefix(rows[0].Assignee, "mola:")
	resolve("complete")
	if got := routes()[later]; got != "→ plan" {
		t.Fatal("follow-up:", got)
	}

	// The same decisions, as the dashboard makes them.
	st, err := store.Open(filepath.Join(proj.Settings.StateDir, "mola.db"))
	check(err)
	defer st.Close()
	eng := &engine.Engine{Project: proj, Store: st}
	find := func(id, state string) routeRow {
		t.Helper()
		rows, err := workRows(t.Context(), eng)
		check(err)
		for _, r := range rows {
			if r.Ticket == id {
				if r.state() != state {
					t.Fatalf("%s is %s, want %s", id, r.state(), state)
				}
				return r
			}
		}
		t.Fatal("missing", id)
		return routeRow{}
	}
	src := ticket.Beads{Dir: repo}
	approve := func(r routeRow) error { return ticket.Approve(t.Context(), src, proj, r.t, r.Decision) }
	seen := find(draft, workUnapproved)
	sh("bd", "label", "add", draft, "urgent")
	if err := approve(seen); err == nil || !strings.Contains(err.Error(), "now routed") {
		t.Fatal("approved a ticket for a flow the operator didn't see", err)
	}
	sh("bd", "label", "remove", draft, "urgent")
	seen = find(draft, workUnapproved)
	sh("bd", "update", draft, "--description", "changed")
	if err := approve(seen); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatal("approved an edited ticket", err)
	}
	if show(draft); slices.Contains(rows[0].Labels, "approved") {
		t.Fatal("a refused approval wrote the label")
	}
	check(approve(find(draft, workUnapproved)))
	find(draft, workRouted)
	check(ticket.Hold(t.Context(), src, "approved", draft))
	find(draft, workUnapproved)
	check(run([]string{"-C", repo, "poll", "plan"}))
	claimed := find(later, workReview)
	check(ticket.Release(t.Context(), src, claimed.t))
	if err := ticket.Release(t.Context(), src, claimed.t); err == nil || !strings.Contains(err.Error(), "nothing was written") {
		t.Fatal("released twice", err)
	}
	find(later, workRouted)
	check(run([]string{"-C", repo, "poll", "plan"}))
	claimed = find(later, workReview)
	sh("bd", "update", later, "--acceptance", "a new requirement")
	if err := ticket.Complete(t.Context(), src, claimed.t, claimed.run.ID); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatal("closed a ticket whose requirements changed", err)
	}
	if show(later); rows[0].Status != "in_progress" {
		t.Fatalf("a refused completion wrote: %+v", rows)
	}
	claimed = find(later, workReview)
	check(ticket.Complete(t.Context(), src, claimed.t, claimed.run.ID))
	if show(later); rows[0].Status != "closed" {
		t.Fatalf("%+v", rows)
	}
}
