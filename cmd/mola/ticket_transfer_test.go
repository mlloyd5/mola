package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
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
	script := "#!/bin/sh\necho \"$*\" >>\"$STUB/calls\"\ntest ! -e \"$STUB/fail\" || { echo 'bd broke' >&2; exit 1; }\ncat \"$STUB/out\"\n"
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

func TestTicketImportFromBeads(t *testing.T) {
	ticketEnv(t)
	fixture, err := os.ReadFile("../../internal/ticketdb/testdata/bd-export.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	calls := stubBeads(t, string(fixture))
	dir := ticketProject(t, "tickets: {source: beads}\n")

	// The one command a Beads project takes, and only with the flag.
	fails(t, dir, "use bd", "export")
	fails(t, dir, "use bd", "import", "-")
	fails(t, dir, "use bd", "import", "--", "-from-beads")
	// The first check lets these parse; the parsed flag is what counts.
	fails(t, dir, "use bd", "import", "-from-beads", "-from-beads=false", "-")
	fails(t, dir, "use bd", "import", "--from-beads=1", "-from-beads=0", "-")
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
		"Set tickets.source: native, then compare mola route | sort with the copy saved before the import.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("summary lacks %q:\n%s", want, out)
		}
	}
	// Still a Beads project until the operator switches.
	fails(t, dir, "use bd", "list")
	fails(t, dir, "delete "+filepath.Join(dir, ".mola", "tickets.db"), "import", "-from-beads", "-default-type", "task")

	if err := os.WriteFile(filepath.Join(dir, "mola.yaml"), []byte("tickets: {source: native}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := show(t, dir, "demo-a4"); got.Status != "in_progress" || got.Assignee != "mola:run-7" {
		t.Fatalf("%+v", got)
	}

	// Links bd export leaves out and assignees that make a ticket wait are
	// listed.
	extra := `{"_type":"issue","id":"demo-b1","title":"Bob's","status":"open","assignee":"bob","issue_type":"task","created_at":"2026-12-19T02:00:00Z",` +
		`"dependencies":[{"issue_id":"demo-b1","depends_on_id":"external:other:cap","type":"blocks"}]}` + "\n"
	if err := os.WriteFile(filepath.Join(os.Getenv("STUB"), "out"), append(fixture, extra...), 0o600); err != nil {
		t.Fatal(err)
	}
	out = squash(ok(t, ticketProject(t, "tickets: {source: beads}\n"), "", "import", "-from-beads", "-default-type", "task"))
	for _, want := range []string{"link not imported blocks external:other:cap 1", "a ticket that waited for one no longer does",
		"mola ticket reopen <id> from a deferred one: demo-b1"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary lacks %q:\n%s", want, out)
		}
	}

	// A failing bd writes nothing.
	other := ticketProject(t, "tickets: {source: beads}\n")
	if err := os.WriteFile(filepath.Join(os.Getenv("STUB"), "fail"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fails(t, other, "bd export: bd broke", "import", "-from-beads")
	noState(t, other)
}

// Moving from Beads beside a mola.db that only saw Beads is quiet; doing the
// import again after deliveries of native revisions warns.
func TestTicketImportFromBeadsAgainWarns(t *testing.T) {
	ticketEnv(t)
	fixture, err := os.ReadFile("../../internal/ticketdb/testdata/bd-export.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	stubBeads(t, string(fixture))
	dir := ticketProject(t, "tickets: {source: beads}\n")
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
	deliver("fix", "demo-a1@0123456789abcdef", "other-1@1")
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

// Every spelling flag takes as true gets past the first check, which only
// lets the command parse its flags.
func TestFromBeadsFlag(t *testing.T) {
	for _, on := range []string{"-from-beads", "--from-beads", "-from-beads=true", "--from-beads=1", "-from-beads=t", "-from-beads=T", "-from-beads=TRUE", "--from-beads=True"} {
		if !fromBeadsFlag([]string{"-default-type", "task", on}) {
			t.Errorf("%s: off", on)
		}
	}
	for _, off := range []string{"-from-beads=false", "--from-beads=0", "-from-beads=", "-from-beads=yes", "---from-beads", "from-beads", "-from-beadsx", "-from"} {
		if fromBeadsFlag([]string{off}) {
			t.Errorf("%s: on", off)
		}
	}
	if fromBeadsFlag([]string{"--", "-from-beads"}) {
		t.Error("after --")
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
