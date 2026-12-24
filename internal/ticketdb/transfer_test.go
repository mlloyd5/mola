package ticketdb

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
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
	r := mustCreate(t, s, Operator, New{Title: "Released", Labels: approved})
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
		// An export doesn't keep the order of tickets filed in one second.
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	if a, b := readyIDs(s), readyIDs(restored); a != b || strings.Count(a, " ") != 1 {
		t.Errorf("ready %q, restored %q", a, b)
	}
	for _, st := range []*Store{s, restored} {
		// A note, a title and a description.
		for _, word := range []string{"parser", "empty", "two"} {
			if found, _ := st.Search(ctx, word, AllWords, 5); len(found) != 1 {
				t.Errorf("search %s: %v", word, found)
			}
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

// idOf is the ID of the ticket in data with this title.
func idOf(t *testing.T, data []byte, title string) string {
	t.Helper()
	for l := range bytes.Lines(data) {
		var r Record
		if err := json.Unmarshal(l, &r); err != nil {
			t.Fatal(err)
		}
		if r.Title == title {
			return r.ID
		}
	}
	t.Fatal("no ticket", title)
	return ""
}

func TestImportRefusals(t *testing.T) {
	data := export(t, busyStore(t))
	token := "ghp_" + strings.Repeat("a1B2", 9)
	// The claimed bug has a claim, a note and more, and isn't closed.
	bug := idOf(t, data, "Crash on empty input")
	other := idOf(t, data, "Follow-up")
	onBug := func(fn func(m map[string]any)) []byte { return replaceLine(t, data, bug, fn) }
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
		{"fraction of a second", ".5Z isn't a UTC time", edit(t, data, func(m map[string]any) {
			m["created_at"] = strings.Replace(m["created_at"].(string), "Z", ".5Z", 1)
		})},
		{"two labels", "a label is listed twice", edit(t, data, func(m map[string]any) { m["labels"] = []any{"x", "x"} })},
		{"two links", "a link is listed twice", onBug(func(m map[string]any) {
			l := map[string]any{"kind": "related", "other": other}
			m["links"] = []any{l, l}
		})},
		{"open with closed_at", "closed_at must be set on a closed ticket and on no other", onBug(func(m map[string]any) {
			m["status"], m["assignee"], m["closed_at"] = "open", "", m["created_at"]
		})},
		{"closed without closed_at", "closed_at must be set", onBug(func(m map[string]any) { m["status"] = "closed" })},
		{"in progress unassigned", "a ticket in progress needs an assignee", onBug(func(m map[string]any) { m["assignee"] = "" })},
		{"updated before created", "updated_at is before created_at", onBug(func(m map[string]any) { m["updated_at"] = "2000-01-01T00:00:00Z" })},
		{"no create", "event 1 must be the create event", onBug(func(m map[string]any) {
			events(m)[0].(map[string]any)["kind"] = "note"
		})},
		{"create by another", "event 1 must be the create event", onBug(func(m map[string]any) { m["created_by"] = "someone" })},
		{"create at another time", "event 1 must be the create event", onBug(func(m map[string]any) {
			events(m)[0].(map[string]any)["at"] = "2000-01-01T00:00:00Z"
		})},
		{"two creates", "event 2 is a second create event", onBug(func(m map[string]any) {
			events(m)[1].(map[string]any)["kind"] = "create"
		})},
		{"deep data", "event 1 data is nested more than 1000 deep", edit(t, data, func(m map[string]any) {
			var v any = map[string]any{}
			for range 1000 {
				v = map[string]any{"a": v}
			}
			events(m)[0].(map[string]any)["data"] = v
		})},
		{"huge number", "event 1 data has a number out of range", bytes.Replace(data, []byte(`"data":{`), []byte(`"data":{"n":1e999,`), 1)},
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
	// b is part of a; a being part of b would keep both open for good. Each
	// kind is judged alone, so parent and waits_for may cross.
	kids := replaceLine(t, data, b.ID, func(m map[string]any) {
		m["links"] = []any{map[string]any{"kind": "parent", "other": a.ID}}
	})
	loop := replaceLine(t, kids, a.ID, func(m map[string]any) {
		m["links"] = []any{map[string]any{"kind": "parent", "other": b.ID}}
	})
	if _, err := ReadExport(options(), bytes.NewReader(loop)); err == nil || !strings.Contains(err.Error(), "parent links form a cycle") {
		t.Fatal(err)
	}
	cross := replaceLine(t, kids, a.ID, func(m map[string]any) {
		m["links"] = []any{map[string]any{"kind": "waits_for", "other": b.ID}}
	})
	if _, err := ReadExport(options(), bytes.NewReader(cross)); err != nil {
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
// relies on that. Nothing is created in the working directory either.
func TestReadExportOpensNothing(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	data := export(t, busyStore(t))
	for _, in := range []string{"{oops\n", string(data), "\n\n"} {
		recs, err := ReadExport(options(), strings.NewReader(in))
		if (err == nil) != (in != "{oops\n") || (in == "\n\n" && len(recs) != 0) {
			t.Fatal(recs, err)
		}
		if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
			t.Fatal(left, err)
		}
	}
}

// What is stored is what was scanned: a key repeated in an event's data
// keeps its last value, as the scanner read it, and nothing else reaches the
// store or a later export.
func TestImportStoresWhatWasScanned(t *testing.T) {
	data := export(t, busyStore(t))
	token := "ghp_" + strings.Repeat("a1B2", 9)
	old := []byte(`{"note":"tried the parser;`)
	if !bytes.Contains(data, old) {
		t.Fatal("no note in the export")
	}
	edited := bytes.Replace(data, old, []byte(`{"note":"key `+token+`","note":"tried the parser;`), 1)
	s := importInto(t, edited)
	if got := export(t, s); !bytes.Equal(got, data) || bytes.Contains([]byte(snapshot(t, s)), []byte(token)) {
		t.Fatalf("stored more than was scanned:\n%s", got)
	}

	// Data as deep as SQLite takes is imported, and numbers keep their form.
	var v any = map[string]any{"n": json.Number("1.50")}
	for range 999 {
		v = map[string]any{"a": v}
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	deep := edit(t, data, func(m map[string]any) {
		events(m)[len(events(m))-1].(map[string]any)["data"] = json.RawMessage(b)
	})
	var first Record
	if err := json.Unmarshal(bytes.SplitN(deep, []byte("\n"), 2)[0], &first); err != nil {
		t.Fatal(err)
	}
	es, err := importInto(t, deep).Events(t.Context(), first.ID)
	if err != nil || !bytes.Equal(es[len(es)-1].Data, b) {
		t.Fatalf("deep data changed: %v", err)
	}
}

// Every refused ticket is reported, each with its line.
func TestImportReportsAll(t *testing.T) {
	data := export(t, busyStore(t))
	lines := bytes.SplitAfter(data, []byte("\n"))
	for _, i := range []int{0, 2} {
		lines[i] = bytes.Replace(lines[i], []byte(`"type":"`), []byte(`"type":"x`), 1)
	}
	_, err := ReadExport(options(), bytes.NewReader(bytes.Join(lines, nil)))
	if err == nil || !strings.Contains(err.Error(), "2 problems, so nothing was imported:") ||
		!strings.Contains(err.Error(), "\n  line 1, ticket ") || !strings.Contains(err.Error(), "\n  line 3, ticket ") {
		t.Fatal(err)
	}
}

// A long refusal lists the first 20 problems and counts the rest; one
// problem says once that nothing was imported.
func TestRefusedShowsTwenty(t *testing.T) {
	var errs Refused
	for i := range 25 {
		errs = append(errs, fmt.Errorf("problem %d", i+1))
	}
	got := errs.Error()
	if !strings.HasPrefix(got, "25 problems, so nothing was imported:\n  problem 1\n") || !strings.Contains(got, "\n  problem 20\n  and 5 more") ||
		strings.Contains(got, "problem 21") || strings.Count(got, "\n") != 21 {
		t.Fatal(got)
	}
	if got := errs[:1].Error(); got != "problem 1; nothing was imported" {
		t.Fatal(got)
	}
}

// A clock set back between creating a ticket and changing it must not put
// updated_at before created_at, which import refuses: one such ticket would
// block restoring the whole export.
func TestClockSetBackStillRestores(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	a := mustCreate(t, s, Operator, New{Title: "a"})
	const later = "2999-01-01T00:00:00Z"
	if _, err := s.db.Exec(`UPDATE tickets SET created_at = ?1, updated_at = ?1; UPDATE ticket_events SET at = ?1`, later); err != nil {
		t.Fatal(err)
	}
	got, err := s.AddLabel(ctx, Operator, a.ID, "x", ticket.Guard{})
	if err != nil || got.UpdatedAt != later {
		t.Fatal(got.UpdatedAt, err)
	}
	importInto(t, export(t, s))
}
