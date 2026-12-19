package ticketdb

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/ticket"
)

// busyStore is a store with every kind of event, run claims and a deferral.
func busyStore(t *testing.T) *Store {
	t.Helper()
	ctx := t.Context()
	s := openTest(t)
	epic := mustCreate(t, s, Operator, New{Title: "Epic <one> & more", Type: "epic"})
	a := mustCreate(t, s, Operator, New{Title: "Crash on empty input", Type: "bug", Priority: ptr(1),
		Description: "line one\nline two", Acceptance: "no crash", Labels: []string{"ui", "approved"},
		Links: []Link{{Parent, epic.ID}}})
	b := mustCreate(t, s, Operator, New{Title: "Follow-up", Links: []Link{{WaitsFor, a.ID}}})
	steps := []error{
		second(s.Claim(ctx, run1, a.ID, rev(a))),
		second(s.Note(ctx, run1, a.ID, "tried the parser; \"quotes\" and ünïcode")),
		second(s.Create(ctx, run1, New{Title: "Found while fixing"})),
		second(s.Edit(ctx, Operator, b.ID, ticket.Guard{}, Edit{Description: ptr("more detail")})),
		second(s.AddLabel(ctx, Operator, b.ID, "later", ticket.Guard{})),
		second(s.RemoveLabel(ctx, Operator, b.ID, "later", ticket.Guard{})),
		second(s.Defer(ctx, Operator, b.ID, ticket.Guard{}, "2030-01-02T03:04:05Z")),
		second(s.Link(ctx, Operator, b.ID, Related, epic.ID, ticket.Guard{})),
		second(s.Unlink(ctx, Operator, b.ID, Related, epic.ID, ticket.Guard{})),
		second(s.CloseTicket(ctx, Operator, epic.ID, ticket.Guard{}, true, "done early")),
		second(s.Reopen(ctx, Operator, epic.ID, ticket.Guard{})),
		second(s.CloseTicket(ctx, Operator, epic.ID, ticket.Guard{}, true, "")),
	}
	if err := errors.Join(steps...); err != nil {
		t.Fatal(err)
	}
	d := mustCreate(t, s, Operator, New{Title: "Someday"})
	if _, err := s.Defer(ctx, Operator, d.ID, ticket.Guard{}, ""); err != nil {
		t.Fatal(err)
	}
	r := mustCreate(t, s, Operator, New{Title: "Released"})
	if err := errors.Join(second(s.Claim(ctx, run2, r.ID, rev(r))), second(s.Release(ctx, Operator, r.ID, ticket.Guard{}))); err != nil {
		t.Fatal(err)
	}
	return s
}

func export(t *testing.T, s *Store) []byte {
	t.Helper()
	var b bytes.Buffer
	if _, err := s.Export(t.Context(), &b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func importInto(t *testing.T, data []byte) *Store {
	t.Helper()
	recs, err := ReadExport(options(), bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	s := openTest(t)
	if err := s.Import(t.Context(), recs); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestExportRoundTrip(t *testing.T) {
	ctx := t.Context()
	s := busyStore(t)
	first := export(t, s)
	if again := export(t, s); !bytes.Equal(first, again) {
		t.Fatalf("two exports differ:\n%s\n%s", first, again)
	}
	lines := strings.Split(strings.TrimSuffix(string(first), "\n"), "\n")
	all, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != len(all) {
		t.Fatalf("%d lines for %d tickets", len(lines), len(all))
	}
	var prev string
	for _, l := range lines {
		var r struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(l), &r); err != nil || r.ID <= prev {
			t.Fatalf("not one ticket per line sorted by ID: %v %q after %q", err, r.ID, prev)
		}
		prev = r.ID
	}
	// The documented field order.
	if !regexp.MustCompile(`^\{"id":.*,"title":.*,"description":.*,"acceptance":.*,"type":.*,"priority":.*,"status":.*,"assignee":.*,"revision":"\d+","created_by":.*,"created_at":.*,"updated_at":.*,"labels":\[.*\],"links":\[.*\],"events":\[\{"revision":"1","at":.*,"actor":.*,"kind":"create","data":\{.*\}\]\}$`).MatchString(lines[0]) {
		t.Fatalf("field order: %s", lines[0])
	}

	restored := importInto(t, first)
	if second := export(t, restored); !bytes.Equal(first, second) {
		t.Fatalf("export, import, export differs:\n%s\n%s", first, second)
	}
	src, dst := s.Source(), restored.Source()
	for _, tk := range all {
		a, err := src.Show(ctx, tk.ID)
		if err != nil {
			t.Fatal(err)
		}
		b, err := dst.Show(ctx, tk.ID)
		if err != nil {
			t.Fatal(err)
		}
		if src.EventID(a) != dst.EventID(b) {
			t.Errorf("%s: event ID %s became %s", tk.ID, src.EventID(a), dst.EventID(b))
		}
		ea, _ := s.Events(ctx, tk.ID)
		eb, _ := restored.Events(ctx, tk.ID)
		strip := func(es []Event) []Event {
			for i := range es {
				es[i].Seq = 0
			}
			return es
		}
		ja, _ := json.Marshal(strip(ea))
		jb, _ := json.Marshal(strip(eb))
		if !bytes.Equal(ja, jb) {
			t.Errorf("%s: events differ:\n%s\n%s", tk.ID, ja, jb)
		}
	}
	// Ready, search over notes and the claim rules read the same.
	readyIDs := func(st *Store) string {
		ready, err := st.Ready(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range ready {
			out = append(out, r.ID)
		}
		return strings.Join(out, " ")
	}
	if a, b := readyIDs(s), readyIDs(restored); a != b || strings.Count(a, " ") != 1 {
		t.Errorf("ready %q, restored %q", a, b)
	}
	for _, st := range []*Store{s, restored} {
		found, _ := st.Search(ctx, "parser", AllWords, 5)
		if len(found) != 1 {
			t.Errorf("search %v", found)
		}
		// run1 claimed once already, in the history.
		if _, err := st.Claim(ctx, run1, all[len(all)-1].ID, rev(all[len(all)-1])); err == nil || !strings.Contains(err.Error(), "already claimed") {
			t.Errorf("claim again: %v", err)
		}
	}
}

func TestExportEmptyStore(t *testing.T) {
	if got := export(t, openTest(t)); len(got) != 0 {
		t.Fatalf("%q", got)
	}
}

func TestImportRefusesNonEmptyStore(t *testing.T) {
	ctx := t.Context()
	data := export(t, busyStore(t))
	recs, err := ReadExport(options(), bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	s := openTest(t)
	mustCreate(t, s, Operator, New{Title: "already here"})
	before := snapshot(t, s)
	if err := s.Import(ctx, recs); !errors.Is(err, ErrNotEmpty) {
		t.Fatal(err)
	}
	if snapshot(t, s) != before {
		t.Fatal("a refused import wrote")
	}
}

// edit returns data with the first line changed by fn as a JSON object.
func edit(t *testing.T, data []byte, fn func(m map[string]any)) []byte {
	t.Helper()
	lines := bytes.SplitN(data, []byte("\n"), 2)
	var m map[string]any
	if err := json.Unmarshal(lines[0], &m); err != nil {
		t.Fatal(err)
	}
	fn(m)
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return append(append(b, '\n'), lines[1]...)
}

func events(m map[string]any) []any { return m["events"].([]any) }

func TestImportRefusals(t *testing.T) {
	data := export(t, busyStore(t))
	token := "ghp_" + strings.Repeat("a1B2", 9)
	secretIn := func(field string) func(map[string]any) {
		return func(m map[string]any) { m[field] = "see " + token }
	}
	cases := []struct {
		name, want string
		data       []byte
	}{
		{"not JSON", "line 2: invalid character", append(append([]byte{}, bytes.SplitN(data, []byte("\n"), 2)[0]...), "\n{oops\n"...)},
		{"two values", "more than one JSON value", bytes.Replace(data, []byte("}\n"), []byte("} {}\n"), 1)},
		{"unknown field", "unknown field color", edit(t, data, func(m map[string]any) { m["color"] = "red" })},
		{"bd export", "use mola ticket import -from-beads", edit(t, data, func(m map[string]any) { m["issue_type"] = "bug" })},
		{"unknown type", "unknown ticket type story", edit(t, data, func(m map[string]any) { m["type"] = "story" })},
		{"unknown status", "unknown status blocked", edit(t, data, func(m map[string]any) { m["status"] = "blocked" })},
		{"priority", "priority 7", edit(t, data, func(m map[string]any) { m["priority"] = 7 })},
		{"empty title", "needs a title", edit(t, data, func(m map[string]any) { m["title"] = "" })},
		{"two-line title", "one line", edit(t, data, func(m map[string]any) { m["title"] = "a\nb" })},
		{"link kind", "unknown link kind blocks", edit(t, data, func(m map[string]any) {
			m["links"] = []any{map[string]any{"kind": "blocks", "other": "mo-zzzz"}}
		})},
		{"missing link", "links to mo-zzzz, which isn't among the tickets imported", edit(t, data, func(m map[string]any) {
			m["links"] = []any{map[string]any{"kind": "related", "other": "mo-zzzz"}}
		})},
		{"self link", "links to itself", edit(t, data, func(m map[string]any) {
			m["links"] = []any{map[string]any{"kind": "related", "other": m["id"]}}
		})},
		{"invalid ID", "line 1: the ticket ID must be", edit(t, data, func(m map[string]any) { m["id"] = "-rf" })},
		{"ID with a space", "line 1: the ticket ID must be", edit(t, data, func(m map[string]any) { m["id"] = "a b" })},
		{"duplicate ID", "used twice", append(append([]byte{}, data...), bytes.SplitN(data, []byte("\n"), 2)[0]...)},
		{"time", "created_at 2026-01-02 isn't a UTC time", edit(t, data, func(m map[string]any) { m["created_at"] = "2026-01-02" })},
		{"no creator", "created_by is empty", edit(t, data, func(m map[string]any) { m["created_by"] = "" })},
		{"empty label", "a label is empty", edit(t, data, func(m map[string]any) { m["labels"] = []any{""} })},
		{"revision without event", "revision 99 needs exactly that many events", edit(t, data, func(m map[string]any) { m["revision"] = "99" })},
		{"event revisions", "event 1 has revision 5", edit(t, data, func(m map[string]any) {
			events(m)[0].(map[string]any)["revision"] = "5"
		})},
		{"event kind", "unknown kind rename", edit(t, data, func(m map[string]any) {
			events(m)[0].(map[string]any)["kind"] = "rename"
		})},
		{"event data", "data isn't a JSON object", edit(t, data, func(m map[string]any) {
			events(m)[0].(map[string]any)["data"] = []any{}
		})},
		{"event actor", "has no actor", edit(t, data, func(m map[string]any) {
			events(m)[0].(map[string]any)["actor"] = ""
		})},
		{"secret title", "title: refusing to import a likely secret", edit(t, data, secretIn("title"))},
		{"secret description", "description: refusing", edit(t, data, secretIn("description"))},
		{"secret acceptance", "acceptance: refusing", edit(t, data, secretIn("acceptance"))},
		{"secret assignee", "assignee: refusing", edit(t, data, secretIn("assignee"))},
		{"secret creator", "created_by: refusing", edit(t, data, secretIn("created_by"))},
		{"secret label", "a label: refusing", edit(t, data, func(m map[string]any) { m["labels"] = []any{token} })},
		{"secret actor", "event 1 actor: refusing", edit(t, data, func(m map[string]any) {
			events(m)[0].(map[string]any)["actor"] = token
		})},
		{"secret note", "event 1 (create) data: refusing", edit(t, data, func(m map[string]any) {
			events(m)[0].(map[string]any)["data"] = map[string]any{"note": "key\n" + token}
		})},
		{"secret key", "event 1 (create) data: refusing", edit(t, data, func(m map[string]any) {
			events(m)[0].(map[string]any)["data"] = map[string]any{token: 1}
		})},
		{"secret ID", "line 1: the ticket ID looks like a secret", edit(t, data, func(m map[string]any) { m["id"] = token })},
		{"secret field name", "unknown field (not shown)", edit(t, data, func(m map[string]any) { m[token] = 1 })},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := ReadExport(options(), bytes.NewReader(c.data))
			if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), token) {
				t.Fatalf("want %q, got %v", c.want, err)
			}
		})
	}
}

func TestImportRefusesCycle(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	a := mustCreate(t, s, Operator, New{Title: "a"})
	b := mustCreate(t, s, Operator, New{Title: "b", Links: []Link{{WaitsFor, a.ID}}})
	c := mustCreate(t, s, Operator, New{Title: "c", Links: []Link{{WaitsFor, b.ID}}})
	data := export(t, s)
	// a waits for c closes a -> c -> b -> a; the store itself would refuse it.
	if _, err := s.Link(ctx, Operator, a.ID, WaitsFor, c.ID, ticket.Guard{}); err == nil {
		t.Fatal("the store took a cycle")
	}
	cyc := replaceLine(t, data, a.ID, func(m map[string]any) {
		m["links"] = []any{map[string]any{"kind": "waits_for", "other": c.ID}}
	})
	if _, err := ReadExport(options(), bytes.NewReader(cyc)); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatal(err)
	}
	// Other kinds may go round.
	ok := replaceLine(t, data, a.ID, func(m map[string]any) {
		m["links"] = []any{map[string]any{"kind": "related", "other": c.ID}}
	})
	if _, err := ReadExport(options(), bytes.NewReader(ok)); err != nil {
		t.Fatal(err)
	}
}

// Import checks again, so a caller can't skip ReadExport, and a refusal
// writes nothing.
func TestImportChecksAgain(t *testing.T) {
	s := openTest(t)
	before := snapshot(t, s)
	recs := []Record{{Ticket: Ticket{ID: "x-1", Title: "t", Type: "story", Status: "open"}, line: 1}}
	if err := s.Import(t.Context(), recs); err == nil || !strings.Contains(err.Error(), "unknown ticket type") {
		t.Fatal(err)
	}
	if snapshot(t, s) != before {
		t.Fatal("wrote")
	}
}

// A refused file never reaches Open, so it creates no tickets.db; the CLI
// relies on that.
func TestReadExportOpensNothing(t *testing.T) {
	dir := t.TempDir()
	if _, err := ReadExport(options(), strings.NewReader("{oops\n")); err == nil {
		t.Fatal("took it")
	}
	if _, err := os.Stat(filepath.Join(dir, ".mola")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if recs, err := ReadExport(options(), strings.NewReader("\n\n")); err != nil || len(recs) != 0 {
		t.Fatal(recs, err)
	}
}
