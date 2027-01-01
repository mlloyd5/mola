package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/store"
)

func noState(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, ".mola")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("state was created:", err)
	}
}

func TestTicketExportImport(t *testing.T) {
	ticketEnv(t)
	src := ticketProject(t, "tickets: {prefix: ab}\n")
	// Nothing to export yet, and looking creates nothing.
	if out := ok(t, src, "", "export"); out != "" {
		t.Fatalf("%q", out)
	}
	noState(t, src)
	a := ok(t, src, "", "new", "Crash", "-type", "bug", "-p", "1", "-label", "approved", "-d", "two\nlines")
	b := ok(t, src, "", "new", "Later", "-blocked-by", a)
	ok(t, src, "", "note", a, "looked at it")
	ok(t, src, "", "label", b, "ui")
	ok(t, src, "", "defer", b)

	out := ok(t, src, "", "export") + "\n"
	file := filepath.Join(t.TempDir(), "tickets.jsonl")
	if got := ok(t, src, "", "export", "-o", file); got != "exported 2 tickets to "+file {
		t.Fatal(got)
	}
	written, err := os.ReadFile(file)
	if err != nil || string(written) != out || strings.Count(out, "\n") != 2 {
		t.Fatalf("%v\n%s\n%s", err, written, out)
	}
	// A replaced file keeps its mode.
	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	ok(t, src, "", "export", "-o", file)
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatal(fi.Mode(), err)
	}
	// Never into the state directory, so never over the store.
	state := filepath.Join(src, ".mola")
	for _, bad := range []string{filepath.Join(state, "tickets.db"), filepath.Join(state, "backup.jsonl"), state + "/../.mola/mola.db"} {
		fails(t, src, "it is in the state directory", "export", "-o", bad)
	}
	link := filepath.Join(t.TempDir(), "db")
	if err := os.Symlink(filepath.Join(state, "tickets.db"), link); err != nil {
		t.Fatal(err)
	}
	fails(t, src, "it is in the state directory", "export", "-o", link)
	if got := ok(t, src, "", "export") + "\n"; got != out {
		t.Fatal("the store changed")
	}

	for _, from := range []string{"file", "stdin"} {
		dst := ticketProject(t, "tickets: {prefix: cd}\n")
		var said string
		if from == "file" {
			said = ok(t, dst, "", "import", file)
		} else {
			said = ok(t, dst, out, "import", "-")
		}
		if !strings.Contains(said, "approved and ready: 1 ") {
			t.Fatal(said)
		}
		if again := ok(t, dst, "", "export") + "\n"; again != out {
			t.Fatalf("%s: export, import, export differs:\n%s\n%s", from, out, again)
		}
		if got := show(t, dst, a); got.Revision != revOf(t, src, a) || len(got.Notes) != 1 {
			t.Fatalf("%s: %+v", from, got)
		}
		// A store with tickets is refused and left as it was.
		if _, err := mola(t, out, "-C", dst, "ticket", "import", "-"); err == nil || !strings.Contains(err.Error(), "already has tickets") ||
			!strings.Contains(err.Error(), "delete "+filepath.Join(dst, ".mola", "tickets.db")) {
			t.Fatal(err)
		}
		if again := ok(t, dst, "", "export") + "\n"; again != out {
			t.Fatal("a refused import changed the store")
		}
	}

	// A refused file creates no store.
	dst := ticketProject(t, "")
	// With no store, export -o writes nothing, and leaves a file as it was.
	backup := filepath.Join(t.TempDir(), "backup.jsonl")
	if err := os.WriteFile(backup, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ok(t, dst, "", "export", "-o", backup); !strings.Contains(got, "was not written") {
		t.Fatal(got)
	}
	if b, err := os.ReadFile(backup); err != nil || string(b) != out {
		t.Fatal("replaced", err)
	}
	noState(t, dst)
	token := "ghp_" + strings.Repeat("a1B2", 9)
	// Nesting SQLite would refuse inside the transaction is refused first.
	deep := strings.Replace(out, `"data":{`, `"data":{"deep":`+strings.Repeat("[", 1000)+strings.Repeat("]", 1000)+",", 1)
	for _, bad := range []string{"{oops\n", strings.Replace(out, "looked at it", "key "+token, 1), strings.Replace(out, `"bug"`, `"story"`, 1), "", deep} {
		_, err := mola(t, bad, "-C", dst, "ticket", "import", "-")
		if err == nil || strings.Contains(err.Error(), token) {
			t.Fatalf("%q: %v", bad, err)
		}
		noState(t, dst)
	}
	fails(t, dst, "usage", "import")
	fails(t, dst, "usage", "import", file, "-default-type", "task")
	fails(t, dst, "-o needs a file", "export", "-o=")

	asRun(t, "r1", func() {
		fails(t, src, "a run can't export", "export")
		fails(t, dst, "a run can't import", "import", file)
		fails(t, dst, "a run can't import", "import", "-from-beads")
	})
	noState(t, dst)
}

// A restore beside a mola.db that has seen revisions says what can go wrong.
func TestTicketImportWarnsAboutRuns(t *testing.T) {
	ticketEnv(t)
	src := ticketProject(t, "")
	ok(t, src, "", "new", "One")
	data := ok(t, src, "", "export")
	dst := ticketProject(t, "")
	st, err := store.Open(filepath.Join(dst, ".mola", "mola.db"))
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	p, err := config.Load(dst)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := cmdTicket(t.Context(), p, p.Secrets(), []string{"import", "-"}, strings.NewReader(data), &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), "a revision that already ran, and is skipped as done") {
		t.Fatalf("%q", stderr.String())
	}
}

// The state directory spelled in another case is the state directory where
// the filesystem ignores case.
func TestExportRefusesStateDirInAnotherCase(t *testing.T) {
	ticketEnv(t)
	src := ticketProject(t, "")
	ok(t, src, "", "new", "One")
	state := filepath.Join(src, ".mola")
	openStore := func() error {
		st, err := store.Open(filepath.Join(state, "mola.db"))
		if err == nil {
			st.Close()
		}
		return err
	}
	if err := openStore(); err != nil {
		t.Fatal(err)
	}
	upper := filepath.Join(src, ".MOLA")
	a, errA := os.Stat(upper)
	b, errB := os.Stat(state)
	if errA != nil || errB != nil || !os.SameFile(a, b) {
		t.Skip("the filesystem is case-sensitive")
	}
	fails(t, src, "it is in the state directory", "export", "-o", filepath.Join(upper, "mola.db"))
	if err := openStore(); err != nil {
		t.Fatal("mola.db was replaced:", err)
	}
}

// stubBeads puts a bd on PATH that logs its arguments and prints the fixture.
func stubBeads(t *testing.T, export string) (calls func() string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\necho \"$*\" >>\"$STUB/calls\"\ntest ! -e \"$STUB/fail\" || { echo 'bd broke' >&2; exit 1; }\ntest ! -e \"$STUB/silent\" || exit 3\ncat \"$STUB/out\"\n"
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"bin/bd": script, "out": export} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("STUB", dir)
	t.Setenv("PATH", filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string {
		b, _ := os.ReadFile(filepath.Join(dir, "calls"))
		os.Remove(filepath.Join(dir, "calls"))
		return string(b)
	}
}

// squash collapses the summary's column padding.
func squash(s string) string { return regexp.MustCompile(` {2,}`).ReplaceAllString(s, " ") }

// The settings can approve what nobody approved in Beads. A ticket without an
// author counts as the operator's.
func TestImportSaysWhatSettingsApprove(t *testing.T) {
	ticketEnv(t)
	dir := ticketProject(t, "agents: {}\nroutes: [{match: {type: bug}, flow: fix}]\n")
	b := &bench{t, dir}
	b.write("flows/fix.yaml", "trigger: {type: ticket}\nlimits: {objective_fields: [issue], max_objective_runs: 2}\nsteps: {s: {shell: 'true'}}\n")
	ownSettings(t, "project_usd_per_day: 5\nautonomy: {approve: {type: bug}}\n")
	line := func(id, author string) string {
		return `{"id":"` + id + `","title":"T","status":"open","priority":2,"issue_type":"bug","created_at":"2026-01-02T03:04:05Z","updated_at":"2026-01-02T03:04:05Z"` + author + "}\n"
	}
	b.write("export.jsonl", line("bd-1", "")+line("bd-2", `,"created_by":"bob"`))
	contains(t, ok(t, dir, "", "import", "-from-beads", filepath.Join(dir, "export.jsonl")),
		"approved and ready: 0 ", "your settings approve 1 more by themselves, and mola serve starts them\n")
}

func TestTicketImportFromBeads(t *testing.T) {
	ticketEnv(t)
	fixture, err := os.ReadFile("../../internal/ticketdb/testdata/bd-export.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	calls := stubBeads(t, string(fixture))
	dir := ticketProject(t, "agents: {}\n")
	if err := os.Mkdir(filepath.Join(dir, ".beads"), 0o700); err != nil {
		t.Fatal(err)
	}

	// Until the import, the tickets may be in Beads; import is the command
	// that goes on.
	fails(t, dir, "mola ticket import -from-beads", "list")
	fails(t, dir, "usage", "import", "-from-beads", "a.jsonl", "b.jsonl")
	if got := calls(); got != "" {
		t.Fatalf("bd ran as %q", got)
	}
	fails(t, dir, "unknown ticket type decision; pass -default-type task", "import", "-from-beads")
	if got := calls(); got != "export\n" {
		t.Fatalf("bd ran as %q", got)
	}
	noState(t, dir)
	fails(t, dir, "unknown default type story", "import", "-from-beads", "-default-type", "story")
	noState(t, dir)
	calls()

	out := squash(ok(t, dir, "", "import", "-from-beads", "-default-type", "task"))
	if got := calls(); got != "export\n" {
		t.Fatalf("bd ran as %q", got)
	}
	for _, want := range []string{
		"imported 8 tickets with 13 events from Beads into " + filepath.Join(dir, ".mola", "tickets.db"),
		"status blocked → deferred", "type decision → task", "link blocks → waits_for",
		"link parent-child → parent", "link discovered-from → discovered_from", "link caused-by → related",
		"note from comments 2", "not imported external_ref", "approved and ready: 1 ",
		"Check mola route before starting serve.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("summary lacks %q:\n%s", want, out)
		}
	}
	fails(t, dir, "delete "+filepath.Join(dir, ".mola", "tickets.db"), "import", "-from-beads", "-default-type", "task")
	calls()
	if got := show(t, dir, "demo-a4"); got.Status != "in_progress" || got.Assignee != "mola:run-7" {
		t.Fatalf("%+v", got)
	}

	// A bd export file, or stdin, needs no bd. Links bd export leaves out and
	// assignees that make a ticket wait are listed.
	extra := `{"_type":"issue","id":"demo-b1","title":"Bob's","status":"open","assignee":"bob","issue_type":"task","created_at":"2026-12-19T02:00:00Z",` +
		`"dependencies":[{"issue_id":"demo-b1","depends_on_id":"external:other:cap","type":"blocks"}]}` + "\n"
	file := filepath.Join(t.TempDir(), "bd-export.jsonl")
	if err := os.WriteFile(file, append(fixture, extra...), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	fromFile := squash(ok(t, ticketProject(t, "agents: {}\n"), "", "import", "-from-beads", file, "-default-type", "task"))
	fromStdin := squash(ok(t, ticketProject(t, "agents: {}\n"), string(append(fixture, extra...)), "import", "-from-beads", "-default-type", "task", "-"))
	for _, out := range []string{fromFile, fromStdin} {
		for _, want := range []string{"imported 9 tickets", "link not imported blocks external:other:cap 1", "a ticket that waited for one no longer does",
			"mola ticket reopen <id> from a deferred one: demo-b1"} {
			if !strings.Contains(out, want) {
				t.Errorf("summary lacks %q:\n%s", want, out)
			}
		}
	}
	if got := calls(); got != "" {
		t.Fatalf("bd ran as %q", got)
	}
	// Without bd and without a file, the error says what to do.
	other := ticketProject(t, "agents: {}\n")
	fails(t, other, "pass the file", "import", "-from-beads")
	fails(t, other, "no such file", "import", "-from-beads", filepath.Join(t.TempDir(), "missing.jsonl"))
	noState(t, other)

	// A failing bd writes nothing.
	t.Setenv("PATH", filepath.Join(os.Getenv("STUB"), "bin"))
	if err := os.WriteFile(filepath.Join(os.Getenv("STUB"), "fail"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err = fails(t, other, "bd export: exit code 1: bd broke", "import", "-from-beads")
	noState(t, other)
	// Only a missing bd gets the hint about a file.
	if strings.Contains(err.Error(), "pass the file") {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(os.Getenv("STUB"), "fail"), filepath.Join(os.Getenv("STUB"), "silent")); err != nil {
		t.Fatal(err)
	}
	fails(t, other, "bd export: exit code 3: no error message", "import", "-from-beads")
	noState(t, other)
}

// stopped is a context that runs do and is then canceled, the first time
// anything asks whether it is done: for an import, once tickets.db is open.
type stopped struct {
	context.Context
	do sync.Once
	fn func()
}

func (s *stopped) Err() error { return context.Canceled }

func (s *stopped) Done() <-chan struct{} {
	s.do.Do(s.fn)
	ch := make(chan struct{})
	close(ch)
	return ch
}

// An import stopped part way leaves an empty tickets.db, which still doesn't
// read as moved, and importing again fills it.
func TestTicketImportStoppedIsNotMoved(t *testing.T) {
	ticketEnv(t)
	dir := ticketProject(t, "agents: {}\n")
	if err := os.Mkdir(filepath.Join(dir, ".beads"), 0o700); err != nil {
		t.Fatal(err)
	}
	p, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	args := []string{"import", "-from-beads", "-default-type", "task", "../../internal/ticketdb/testdata/bd-export.jsonl"}
	var stdout, stderr bytes.Buffer
	if err := cmdTicket(ctx, p, p.Secrets(), args, nil, &stdout, &stderr); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	fails(t, dir, "mola ticket import -from-beads", "list")
	fails(t, dir, "mola ticket import -from-beads", "new", "Too early")
	ok(t, dir, "", args...)
	ok(t, dir, "", "list")
}

// A stopped import never removes tickets.db: another process may have
// written to it since the import created it.
func TestTicketImportStoppedKeepsOtherWrites(t *testing.T) {
	ticketEnv(t)
	dir := ticketProject(t, "")
	line := `{"id":"t-aaaa","title":"Old","description":"","acceptance":"","type":"task","priority":2,"status":"open","assignee":"","revision":"1",` +
		`"created_by":"operator","created_at":"2026-12-01T00:00:00Z","updated_at":"2026-12-01T00:00:00Z","labels":[],"links":[],` +
		`"events":[{"revision":"1","at":"2026-12-01T00:00:00Z","actor":"operator","kind":"create","data":{}}]}`
	p, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	var filed string
	ctx := &stopped{Context: t.Context(), fn: func() { filed = ok(t, dir, "", "new", "Filed meanwhile") }}
	var stdout, stderr bytes.Buffer
	if err := cmdTicket(ctx, p, p.Secrets(), []string{"import", "-"}, strings.NewReader(line), &stdout, &stderr); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if got := ids(decode[[]jsonTicket](t, ok(t, dir, "", "list", "-json"))); filed == "" || got != filed {
		t.Fatalf("filed %q, left %q", filed, got)
	}
	if _, err := mola(t, line, "-C", dir, "ticket", "import", "-"); err == nil || !strings.Contains(err.Error(), "already has tickets") {
		t.Fatal(err)
	}
}

// Moving from Beads beside a mola.db that only saw Beads is quiet: its event
// IDs end in a 16-hex-digit hash, not a revision, even when every digit is
// decimal, and stay as inert history. Doing the
// import again after deliveries of native revisions warns.
func TestTicketImportFromBeadsAgainWarns(t *testing.T) {
	ticketEnv(t)
	fixture, err := os.ReadFile("../../internal/ticketdb/testdata/bd-export.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	stubBeads(t, string(fixture))
	dir := ticketProject(t, "agents: {}\n")
	state := filepath.Join(dir, ".mola")
	deliver := func(flow string, ids ...string) {
		t.Helper()
		st, err := store.Open(filepath.Join(state, "mola.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		var evs []event.Event
		for _, id := range ids {
			evs = append(evs, event.Event{ID: id})
		}
		if err := st.Enqueue(t.Context(), flow, "", "1", evs); err != nil {
			t.Fatal(err)
		}
	}
	importBeads := func() string {
		t.Helper()
		p, err := config.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		if err := cmdTicket(t.Context(), p, p.Secrets(), []string{"import", "-from-beads", "-default-type", "task"}, nil, &stdout, &stderr); err != nil {
			t.Fatal(err)
		}
		return stderr.String()
	}
	// A Beads event ID, and a native one for a ticket not imported.
	deliver("fix", "demo-a1@0123456789abcdef", "demo-a2@0123456789012345", "other-1@1")
	if got := importBeads(); got != "" {
		t.Fatalf("the first move warned: %q", got)
	}
	for _, f := range []string{"tickets.db", "tickets.db-wal", "tickets.db-shm"} {
		if err := os.Remove(filepath.Join(state, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	deliver("plan", "demo-a1@1")
	if got := importBeads(); !strings.Contains(got, "a revision that already ran, and is skipped as done") {
		t.Fatalf("no warning: %q", got)
	}
}

// A failed write leaves the old file whole and no temporary file behind.
func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tickets.jsonl")
	if err := os.WriteFile(path, []byte("good\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	_, err := writeFileAtomic(path, func(w io.Writer) (int, error) {
		io.WriteString(w, "half")
		return 0, errors.New("broke")
	})
	if err == nil {
		t.Fatal("no error")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "good\n" {
		t.Fatalf("%q %v", b, err)
	}
	if n, err := writeFileAtomic(path, func(w io.Writer) (int, error) { _, err := io.WriteString(w, "new\n"); return 1, err }); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "new\n" {
		t.Fatalf("%q %v", b, err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o640 {
		t.Fatal(fi.Mode(), err)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 1 {
		t.Fatal(left, err)
	}
}
