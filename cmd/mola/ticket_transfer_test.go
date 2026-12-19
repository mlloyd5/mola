package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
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

	for _, from := range []string{"file", "stdin"} {
		dst := ticketProject(t, "tickets: {prefix: cd}\n")
		if from == "file" {
			ok(t, dst, "", "import", file)
		} else {
			ok(t, dst, out, "import", "-")
		}
		if again := ok(t, dst, "", "export") + "\n"; again != out {
			t.Fatalf("%s: export, import, export differs:\n%s\n%s", from, out, again)
		}
		if got := show(t, dst, a); got.Revision != revOf(t, src, a) || len(got.Notes) != 1 {
			t.Fatalf("%s: %+v", from, got)
		}
		// A store with tickets is refused and left as it was.
		if _, err := mola(t, out, "-C", dst, "ticket", "import", "-"); err == nil || !strings.Contains(err.Error(), "already has tickets") {
			t.Fatal(err)
		}
		if again := ok(t, dst, "", "export") + "\n"; again != out {
			t.Fatal("a refused import changed the store")
		}
	}

	// A refused file creates no store.
	dst := ticketProject(t, "")
	token := "ghp_" + strings.Repeat("a1B2", 9)
	for _, bad := range []string{"{oops\n", strings.Replace(out, "looked at it", "key "+token, 1), strings.Replace(out, `"bug"`, `"story"`, 1), ""} {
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
	if !strings.Contains(stderr.String(), "already ran and be skipped") {
		t.Fatalf("%q", stderr.String())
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
		"note from comments 2", "not imported external_ref", "Compare mola route",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("summary lacks %q:\n%s", want, out)
		}
	}
	// Still a Beads project until the operator switches.
	fails(t, dir, "use bd", "list")
	fails(t, dir, "already has tickets", "import", "-from-beads", "-default-type", "task")

	if err := os.WriteFile(filepath.Join(dir, "mola.yaml"), []byte("tickets: {source: native}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := show(t, dir, "demo-a4"); got.Status != "in_progress" || got.Assignee != "mola:run-7" {
		t.Fatalf("%+v", got)
	}

	// A failing bd writes nothing.
	other := ticketProject(t, "tickets: {source: beads}\n")
	if err := os.WriteFile(filepath.Join(os.Getenv("STUB"), "fail"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fails(t, other, "bd export: bd broke", "import", "-from-beads")
	noState(t, other)
}
