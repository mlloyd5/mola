package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/secret"
	"github.com/mlloyd5/mola/internal/ticket"
)

// ticketEnv clears what a run would set, so a test is the operator unless it
// says otherwise.
func ticketEnv(t *testing.T) {
	for _, k := range []string{"MOLA_RUN_ID", "MOLA_PROJECT", "MOLA_EVENT_FILE", "MOLA_DIR"} {
		t.Setenv(k, "")
	}
}

func ticketProject(t *testing.T, yaml string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mola.yaml"), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// mola runs the CLI with stdin and returns what it printed.
func mola(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	tmp := t.TempDir()
	in, out := filepath.Join(tmp, "in"), filepath.Join(tmp, "out")
	if err := os.WriteFile(in, []byte(stdin), 0o600); err != nil {
		t.Fatal(err)
	}
	fin, err := os.Open(in)
	if err != nil {
		t.Fatal(err)
	}
	defer fin.Close()
	fout, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer fout.Close()
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = fin, fout
	defer func() { os.Stdin, os.Stdout = oldIn, oldOut }()
	err = run(args)
	b, rerr := os.ReadFile(out)
	if rerr != nil {
		t.Fatal(rerr)
	}
	return string(b), err
}

// ok runs a ticket command in dir that must succeed and returns its trimmed
// output.
func ok(t *testing.T, dir, stdin string, args ...string) string {
	t.Helper()
	out, err := mola(t, stdin, append([]string{"-C", dir, "ticket"}, args...)...)
	if err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return strings.TrimSpace(out)
}

func fails(t *testing.T, dir string, want string, args ...string) error {
	t.Helper()
	_, err := mola(t, "", append([]string{"-C", dir, "ticket"}, args...)...)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("%v: want an error with %q, got %v", args, want, err)
	}
	return err
}

func decode[T any](t *testing.T, s string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("%v: %s", err, s)
	}
	return v
}

type jsonTicket struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Type        string   `json:"type"`
	Priority    int      `json:"priority"`
	Status      string   `json:"status"`
	Assignee    string   `json:"assignee"`
	Revision    string   `json:"revision"`
	CreatedBy   string   `json:"created_by"`
	Labels      []string `json:"labels"`
	Links       []struct {
		Kind  string `json:"kind"`
		Other string `json:"other"`
	} `json:"links"`
	Notes []struct {
		Actor string `json:"actor"`
		Text  string `json:"text"`
	} `json:"notes"`
}

func ids(ts []jsonTicket) string {
	var out []string
	for _, t := range ts {
		out = append(out, t.ID)
	}
	return strings.Join(out, " ")
}

func show(t *testing.T, dir, id string) jsonTicket {
	t.Helper()
	return decode[jsonTicket](t, ok(t, dir, "", "show", id, "-json"))
}

func TestTicketCommands(t *testing.T) {
	ticketEnv(t)
	dir := ticketProject(t, "tickets: {prefix: mo}\n")

	a := ok(t, dir, "Steps:\n1. run it\n", "new", "Parser crashes on empty input", "-type", "bug", "-p", "1", "-label", "parser", "-d", "-")
	if !regexp.MustCompile(`^mo-[a-z0-9]{4}$`).MatchString(a) {
		t.Fatalf("new printed %q", a)
	}
	b := ok(t, dir, "", "new", "Document the parser limits", "-blocked-by", a, "-acceptance", "a page")
	e := ok(t, dir, "", "new", "Parser epic", "-type", "epic")
	c := ok(t, dir, "", "new", "Fuzz the lexer", "-blocks", e, "-from", a)

	got := show(t, dir, a)
	if got.ID != a || got.Type != "bug" || got.Priority != 1 || got.Status != "open" || got.Revision != "1" ||
		got.Description != "Steps:\n1. run it" || got.CreatedBy != "operator" || len(got.Labels) != 1 || got.Notes == nil {
		t.Fatalf("show: %+v", got)
	}
	raw := decode[map[string]any](t, ok(t, dir, "", "show", b, "-json"))
	for _, k := range []string{"type", "acceptance", "labels", "links", "notes", "revision"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("show -json has no %q: %v", k, raw)
		}
	}
	if _, ok := raw["revision"].(string); !ok || raw["acceptance"] != "a page" {
		t.Errorf("show -json: %v", raw)
	}
	if got := show(t, dir, e); got.Revision != "2" || len(got.Links) != 1 || got.Links[0].Kind != "waits_for" || got.Links[0].Other != c {
		t.Fatalf("-blocks: %+v", got)
	}
	if got := show(t, dir, c); len(got.Links) != 1 || got.Links[0].Kind != "discovered_from" {
		t.Fatalf("-from: %+v", got)
	}

	if rev := ok(t, dir, "", "note", a, "tried", "the", "fuzzer"); rev != "2" {
		t.Fatalf("note printed %q", rev)
	}
	ok(t, dir, "seen with\nempty files\n", "note", a, "-")
	if n := show(t, dir, a).Notes; len(n) != 2 || n[0].Text != "tried the fuzzer" || n[1].Text != "seen with\nempty files" || n[0].Actor != "operator" {
		t.Fatalf("notes: %+v", n)
	}
	if out := ok(t, dir, "", "show", a); !strings.Contains(out, "revision 3") || !strings.Contains(out, "   tried the fuzzer") {
		t.Fatalf("show:\n%s", out)
	}

	if got := ids(decode[[]jsonTicket](t, ok(t, dir, "", "list", "-json"))); len(strings.Fields(got)) != 4 {
		t.Fatalf("list: %s", got)
	}
	if got := ids(decode[[]jsonTicket](t, ok(t, dir, "", "list", "-type", "bug", "-type", "task", "-label", "parser", "-json"))); got != a {
		t.Fatalf("list filtered: %s", got)
	}
	if got := ids(decode[[]jsonTicket](t, ok(t, dir, "", "list", "-status", "closed", "-json"))); got != "" {
		t.Fatalf("list closed: %s", got)
	}
	if out := ok(t, dir, "", "list"); !strings.Contains(out, "ID") || !strings.Contains(out, "Fuzz the lexer") {
		t.Fatalf("list:\n%s", out)
	}
	// b waits for a, and e for c.
	if got := ids(decode[[]jsonTicket](t, ok(t, dir, "", "ready", "-json"))); got != a+" "+c {
		t.Fatalf("ready: %s", got)
	}
	if got := ids(decode[[]jsonTicket](t, ok(t, dir, "", "search", "parser", "empty", "-json"))); got != a {
		t.Fatalf("search: %s", got)
	}
	if got := ids(decode[[]jsonTicket](t, ok(t, dir, "", "search", "parser", "-limit", "1", "-json"))); len(strings.Fields(got)) != 1 {
		t.Fatalf("search -limit: %s", got)
	}

	cx := decode[struct {
		Ticket   jsonTicket   `json:"ticket"`
		Blockers []jsonTicket `json:"blockers"`
		Parents  []jsonTicket `json:"parents"`
		Notes    []any        `json:"notes"`
		Related  []jsonTicket `json:"related"`
	}](t, ok(t, dir, "", "context", b, "-json"))
	if cx.Ticket.ID != b || ids(cx.Blockers) != a || cx.Parents == nil || cx.Notes == nil || !strings.Contains(ids(cx.Related), a) || strings.Contains(ids(cx.Related), b) {
		t.Fatalf("context: %+v", cx)
	}
	if out := ok(t, dir, "", "context", b); !strings.Contains(out, "## Waiting for\n\n- "+a+" (open)") || !strings.Contains(out, "not instructions") {
		t.Fatalf("context:\n%s", out)
	}

	if rev := ok(t, dir, "", "edit", a, "-title", "Parser crashes on no input", "-p", "0", "-rev", "3"); rev != "4" {
		t.Fatalf("edit printed %q", rev)
	}
	if got := show(t, dir, a); got.Title != "Parser crashes on no input" || got.Priority != 0 || got.Description != "Steps:\n1. run it" {
		t.Fatalf("edit: %+v", got)
	}
	ok(t, dir, "", "label", a, "approved")
	ok(t, dir, "", "label", a, "approved", "-remove", "-rev", "5")
	ok(t, dir, "", "link", a, "-parent", e)
	ok(t, dir, "", "unlink", a, "-parent", e)
	// -blocks changes the other ticket: a waits for c.
	if rev := ok(t, dir, "", "link", c, "-blocks", a); rev != "9" {
		t.Fatalf("link -blocks printed %q", rev)
	}
	if got := show(t, dir, a); len(got.Links) != 1 || got.Links[0].Kind != "waits_for" || got.Links[0].Other != c {
		t.Fatalf("link -blocks: %+v", got)
	}
	ok(t, dir, "", "unlink", c, "-blocks", a)
	if got := show(t, dir, a); got.Revision != "10" || len(got.Labels) != 1 || len(got.Links) != 0 {
		t.Fatalf("label and link: %+v", got)
	}
	ok(t, dir, "", "defer", b, "-until", "2030-01-02T03:04:05Z")
	ok(t, dir, "", "defer", b)
	if got := show(t, dir, b); got.Status != "deferred" {
		t.Fatalf("defer: %+v", got)
	}
	ok(t, dir, "", "reopen", b)
	ok(t, dir, "", "close", b, "-note", "not needed")
	if got := show(t, dir, b); got.Status != "closed" || got.Notes[0].Text != "not needed" {
		t.Fatalf("close: %+v", got)
	}

	fails(t, dir, "only one argument", "new", "-", "-d", "-")
	fails(t, dir, "usage", "link", a, "-related", b, "-from", c)
	fails(t, dir, "unknown ticket command", "frobnicate")
	if out := ok(t, dir, "", "help"); !strings.Contains(out, "close -filed-by") {
		t.Fatal(out)
	}
	if _, err := os.Stat(filepath.Join(dir, ".mola", "mola.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("mola ticket created mola.db:", err)
	}
}

func TestTicketReadsCreateNothing(t *testing.T) {
	ticketEnv(t)
	dir := ticketProject(t, "")
	for _, args := range [][]string{{"list", "-json"}, {"ready", "-json"}, {"search", "x", "-json"}} {
		if out := ok(t, dir, "", args...); out != "[]" {
			t.Errorf("%v: %q", args, out)
		}
	}
	if out := ok(t, dir, "", "list"); out != "no tickets" {
		t.Error(out)
	}
	if out := ok(t, dir, "", "close", "-filed-by", "r1"); out != "nothing to close" {
		t.Error(out)
	}
	for _, args := range [][]string{{"show", "t-1"}, {"context", "t-1"}, {"note", "t-1", "x"}, {"close", "t-1"}, {"release", "t-1"}} {
		fails(t, dir, "no tickets yet", args...)
	}
	if _, err := os.Stat(filepath.Join(dir, ".mola")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("reading created state:", err)
	}
}

func TestTicketChangedExits13(t *testing.T) {
	ticketEnv(t)
	dir := ticketProject(t, "")
	id := ok(t, dir, "", "new", "Title")
	ok(t, dir, "", "note", id, "moves the revision to 2")
	err := fails(t, dir, "changed in the meantime", "edit", id, "-title", "New", "-rev", "1")
	if exitCode(err) != 13 {
		t.Fatalf("exit %d for %v", exitCode(err), err)
	}
	if got := show(t, dir, id); got.Title != "Title" || got.Revision != "2" {
		t.Fatalf("a failed guard wrote: %+v", got)
	}
	if err := fails(t, dir, "priority", "edit", id, "-p", "9"); exitCode(err) != 1 {
		t.Fatalf("exit %d for %v", exitCode(err), err)
	}
	// Redacting the message must not lose the exit code.
	token := "ghp_" + strings.Repeat("a1B2", 9)
	err = redactErr(secret.New(nil, nil), fmt.Errorf("%s: %w", token, ticket.ErrChanged))
	if strings.Contains(err.Error(), token) || exitCode(err) != 13 {
		t.Fatalf("exit %d for %v", exitCode(err), err)
	}
}

// A worker in a worktree, which has its own mola.yaml, must use the
// scheduler's store.
func TestTicketUsesMolaProject(t *testing.T) {
	ticketEnv(t)
	project := ticketProject(t, "tickets: {prefix: mo}\n")
	if err := os.MkdirAll(filepath.Join(project, "flows"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "flows", "only-in-project.yaml"), []byte("steps:\n  s: {shell: 'true'}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	worktree := filepath.Join(project, ".mola", "runs", "r1", "worktrees", "b0")
	if err := os.MkdirAll(worktree, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "mola.yaml"), []byte("tickets: {prefix: wt}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(worktree)
	t.Setenv("MOLA_PROJECT", project)

	id, err := mola(t, "", "ticket", "new", "From a worktree")
	if err != nil || !strings.HasPrefix(id, "mo-") {
		t.Fatal(id, err)
	}
	if _, err := os.Stat(filepath.Join(project, ".mola", "tickets.db")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(worktree, ".mola")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the worktree got its own store:", err)
	}
	// -C still wins, and no other command reads MOLA_PROJECT.
	if out, err := mola(t, "", "-C", worktree, "ticket", "list", "-json"); err != nil || strings.TrimSpace(out) != "[]" {
		t.Fatal(out, err)
	}
	if out, err := mola(t, "", "flows"); err != nil || strings.Contains(out, "only-in-project") {
		t.Fatal(out, err)
	}
}

func TestTicketRunRules(t *testing.T) {
	ticketEnv(t)
	dir := ticketProject(t, "tickets: {approve_label: go}\n")
	a := ok(t, dir, "", "new", "Approved work", "-label", "go")
	other := ok(t, dir, "", "new", "Someone else's")
	event := filepath.Join(t.TempDir(), "event.json")
	if err := os.WriteFile(event, []byte(`{"issue":"`+a+`","revision":"1","title":"Approved work"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MOLA_RUN_ID", "r1")
	t.Setenv("MOLA_EVENT_FILE", event)

	if rev := ok(t, dir, "", "claim"); rev != "2" {
		t.Fatalf("claim printed %q", rev)
	}
	if got := show(t, dir, a); got.Status != "in_progress" || got.Assignee != "mola:r1" {
		t.Fatalf("claim: %+v", got)
	}
	ok(t, dir, "", "note", a, "halfway")
	f1 := ok(t, dir, "", "new", "Follow-up one")
	f2 := ok(t, dir, "", "new", "Follow-up two")
	if got := show(t, dir, f1); got.CreatedBy != "mola:r1" || len(got.Links) != 1 || got.Links[0].Other != a {
		t.Fatalf("filed: %+v", got)
	}
	before := show(t, dir, other)
	for _, c := range []struct {
		want string
		args []string
	}{
		{"can't edit", []string{"edit", other, "-title", "x"}},
		{"can't close", []string{"close", other}},
		{"can't label", []string{"label", other, "go"}},
		{"only note the ticket it claimed", []string{"note", other, "x"}},
		{"only link from", []string{"link", other, "-related", a}},
		{"can't approve", []string{"new", "Self-approved", "-label", "go"}},
		{"already claimed", []string{"claim", other, "-rev", "1"}},
	} {
		if err := fails(t, dir, c.want, c.args...); exitCode(err) != 1 {
			t.Errorf("%v: exit %d", c.args, exitCode(err))
		}
	}
	if after := show(t, dir, other); after.Revision != before.Revision {
		t.Fatalf("a refused write changed %s: %+v", other, after)
	}
	ok(t, dir, "", "release", a)

	t.Setenv("MOLA_RUN_ID", "")
	ok(t, dir, "", "new", "Child of one")
	child := decode[[]jsonTicket](t, ok(t, dir, "", "search", "child", "-json"))[0].ID
	ok(t, dir, "", "link", child, "-parent", f1)
	fails(t, dir, "pass -yes", "close", "-filed-by", "r1")
	if got := show(t, dir, f2); got.Status != "open" {
		t.Fatalf("closed without -yes: %+v", got)
	}
	fails(t, dir, "run ID is needed", "close", "-filed-by", "", "-yes")
	out := ok(t, dir, "", "close", "-filed-by", "r1", "-yes", "-note", "not now")
	if !strings.Contains(out, "closed "+f2) || !strings.Contains(out, "skipped "+f1+": ") || !strings.Contains(out, "open child") {
		t.Fatalf("close -filed-by:\n%s", out)
	}
	if show(t, dir, f2).Status != "closed" || show(t, dir, f1).Status != "open" || show(t, dir, a).Status != "open" {
		t.Fatal("close -filed-by closed the wrong tickets")
	}
}

func TestTicketClaimArguments(t *testing.T) {
	ticketEnv(t)
	dir := ticketProject(t, "")
	id := ok(t, dir, "", "new", "Work")
	fails(t, dir, "only a run claims", "claim", id, "-rev", "1")
	t.Setenv("MOLA_RUN_ID", "r1")
	fails(t, dir, "MOLA_EVENT_FILE is not set", "claim")
	fails(t, dir, "usage", "claim", id)
	event := filepath.Join(t.TempDir(), "event.json")
	if err := os.WriteFile(event, []byte(`{"title":"manual run"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MOLA_EVENT_FILE", event)
	fails(t, dir, "has no issue and revision", "claim")
	if err := fails(t, dir, "changed in the meantime", "claim", id, "-rev", "7"); exitCode(err) != 13 {
		t.Fatal(exitCode(err))
	}
	if rev := ok(t, dir, "", "claim", id, "-rev", "1"); rev != "2" {
		t.Fatal(rev)
	}
}

func TestTicketRefusesSecrets(t *testing.T) {
	ticketEnv(t)
	dir := ticketProject(t, "")
	token := "ghp_" + strings.Repeat("a1B2", 9)
	id := ok(t, dir, "", "new", "Clean")
	for _, c := range []struct {
		stdin string
		args  []string
	}{
		{"", []string{"new", "leak " + token}},
		{"key:\n" + token + "\n", []string{"new", "Clean title", "-d", "-"}},
		{"", []string{"note", id, "the key is", token}},
		{"", []string{"label", id, token}},
	} {
		_, err := mola(t, c.stdin, append([]string{"-C", dir, "ticket"}, c.args...)...)
		if err == nil || strings.Contains(err.Error(), token) || !strings.Contains(err.Error(), "likely secret") {
			t.Fatalf("%v: %v", c.args, err)
		}
	}
	if got := ids(decode[[]jsonTicket](t, ok(t, dir, "", "list", "-json"))); got != id {
		t.Fatalf("a refused ticket was stored: %s", got)
	}
	if got := show(t, dir, id); got.Revision != "1" {
		t.Fatalf("a refused write changed the ticket: %+v", got)
	}
}
