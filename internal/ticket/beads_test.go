package ticket

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Event IDs are stored in the inbox. If this value changes, every ticket that
// was already queued or run counts as new work.
func TestBeadsEventIDIsStable(t *testing.T) {
	for want, tk := range map[string]Ticket{
		"x-1@73384cd4bf30c686": {ID: "x-1", UpdatedAt: "day 1", Title: "T", Type: "bug", Priority: 1},
		// Pins field order and JSON escaping; labels, status, assignee and
		// revision don't count.
		"x-1@8625aba03c22c244": {ID: "x-1", UpdatedAt: "2026-01-02T03:04:05Z", Title: "T <1> & more", Description: "D\nline é",
			Acceptance: "A", Type: "bug", Priority: 2, Labels: []string{"approved"}, Status: "in_progress", Assignee: "mola:r1", Revision: "-42"},
	} {
		if got := (Beads{}).EventID(tk); got != want {
			t.Errorf("EventID = %s, want %s", got, want)
		}
	}
}

// stubBD puts a bd on PATH that records each call's arguments, one per line
// separated by "|", prints $STUB/out and exits with $STUB/code.
func stubBD(t *testing.T) (dir string, calls func() []string) {
	t.Helper()
	dir = t.TempDir()
	script := `#!/bin/sh
log="$STUB/calls"
sep=""
for a in "$@"; do printf '%s%s' "$sep" "$a" >>"$log"; sep="|"; done
echo >>"$log"
test ! -e "$STUB/err" || cat "$STUB/err" >&2
test ! -e "$STUB/out" || cat "$STUB/out"
exit $(cat "$STUB/code" 2>/dev/null || echo 0)
`
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "bd"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUB", dir)
	t.Setenv("PATH", filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir, func() []string {
		b, err := os.ReadFile(filepath.Join(dir, "calls"))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	}
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestBeadsCommands(t *testing.T) {
	dir, calls := stubBD(t)
	b := Beads{Dir: t.TempDir()}
	ctx := t.Context()
	write(t, dir, "out", `[{"id":"w-1","revision":"-42"}]`)
	if _, err := b.List(ctx, "open", "in_progress"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	tk, err := b.Show(ctx, "w-1")
	if err != nil || tk.Revision != "-42" {
		t.Fatal(tk, err)
	}
	write(t, dir, "out", "")
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(b.AddLabel(ctx, "w-1", "approved", Guard{}))
	check(b.RemoveLabel(ctx, "w-1", "approved", Guard{}))
	// The two updates the operator's decisions make today.
	check(Release(ctx, b, Ticket{ID: "w-1", Status: "in_progress", Assignee: "mola:r1"}))
	open, none := "open", ""
	closed := "closed"
	check(b.Update(ctx, "w-1", Guard{Revision: "-42", Assignee: &none, Status: &open}, Change{Status: &closed, Note: "n"}))
	want := []string{
		"list|--status|open,in_progress|--limit|0|--json",
		"ready|--unassigned|--limit|0|--json",
		"show|--json|w-1",
		"label|add|w-1|approved",
		"label|remove|w-1|approved",
		"update|w-1|--if-assignee|mola:r1|--if-status|in_progress|--status|open|--assignee|",
		"update|w-1|--if-revision|-42|--if-assignee||--if-status|open|--status|closed|--append-notes|n",
	}
	if got := calls(); !reflect.DeepEqual(got, want) {
		t.Fatalf("bd calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestBeadsRefusals(t *testing.T) {
	dir, calls := stubBD(t)
	b := Beads{Dir: t.TempDir()}
	ctx := t.Context()

	if err := b.AddLabel(ctx, "w-1", "approved", Guard{Revision: "1"}); err == nil {
		t.Fatal("dropped a label guard")
	}
	if _, err := b.Show(ctx, "-rf"); err == nil || !strings.Contains(err.Error(), "invalid ticket ID") {
		t.Fatal(err)
	}
	if got := calls(); got != nil {
		t.Fatal("ran bd for a refused call:", got)
	}

	write(t, dir, "out", "  \n")
	if ts, err := b.Ready(ctx); err != nil || ts != nil {
		t.Fatal("empty output:", ts, err)
	}
	write(t, dir, "out", `[{"id":"../x"}]`)
	if _, err := b.Ready(ctx); err == nil || !strings.Contains(err.Error(), "unexpected ticket ID") {
		t.Fatal(err)
	}
	write(t, dir, "out", `[{"id":"w-1"}]`)
	if _, err := b.Show(ctx, "w-1"); err == nil || !strings.Contains(err.Error(), "no revision") {
		t.Fatal(err)
	}

	write(t, dir, "out", "")
	write(t, dir, "code", "13")
	if err := b.Update(ctx, "w-1", Guard{}, Change{}); !errors.Is(err, ErrChanged) || err.Error() != "the ticket changed in the meantime; nothing was written" {
		t.Fatal(err)
	}
	write(t, dir, "code", "1")
	write(t, dir, "err", "Error: no such issue\nmore detail\n")
	if err := b.Update(ctx, "w-1", Guard{}, Change{}); err == nil || err.Error() != "bd update: Error: no such issue" {
		t.Fatal(err)
	}
}
