package ticketdb

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// testdata/bd-export.jsonl has the shape bd 1.4.0's export writes, with
// every status, type and dependency kind the mapping names.
func bdExport(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/bd-export.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestFromBeadsMapping(t *testing.T) {
	ctx := t.Context()
	recs, sum, err := FromBeads(options(), bdExport(t), "task")
	if err != nil {
		t.Fatal(err)
	}
	s := openTest(t)
	if err := s.Import(ctx, recs); err != nil {
		t.Fatal(err)
	}
	get := func(id string) Ticket {
		t.Helper()
		tk, err := s.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return tk
	}
	a1 := get("demo-a1")
	if a1.Type != "bug" || a1.Priority != 1 || a1.Status != StatusOpen || a1.Description != "Steps:\n1. run it" ||
		a1.Acceptance != "no crash" || !slices.Equal(a1.Labels, []string{"approved", "ui"}) || a1.CreatedBy != "alice" {
		t.Errorf("a1: %+v", a1)
	}
	// Times in the store's layout: UTC, to the second.
	if a1.CreatedAt != "2026-12-19T02:00:00Z" || a1.UpdatedAt != "2026-12-19T02:10:00Z" {
		t.Errorf("a1 times: %s %s", a1.CreatedAt, a1.UpdatedAt)
	}
	// create, design, two comments, notes: the revision is the number of events.
	events, err := s.Events(ctx, "demo-a1")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range events {
		got = append(got, fmt.Sprintf("%d %s %s %s %s", e.Revision, e.Kind, e.At, e.Actor, e.Data))
	}
	want := []string{
		`1 create 2026-12-19T02:00:00Z alice {"acceptance":"no crash","description":"Steps:\n1. run it","imported_from":"beads","labels":["approved","ui"],"links":[],"priority":1,"status":"open","title":"Crash on empty input","type":"bug"}`,
		`2 note 2026-12-19T02:00:00Z beads {"note":"Design:\ncheck the parser first"}`,
		`3 note 2026-12-19T02:01:00Z bob {"note":"seen it too"}`,
		`4 note 2026-12-19T02:02:00Z beads {"note":"\u003cb\u003estill\u003c/b\u003e \u0026 again"}`,
		`5 note 2026-12-19T02:10:00Z beads {"note":"first note\nsecond note"}`,
	}
	if !slices.Equal(got, want) || a1.Revision != 5 {
		t.Errorf("a1 events (revision %d):\n%s\nwant\n%s", a1.Revision, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Notes and comments are searchable like native notes.
	if found, _ := s.Search(ctx, "seen", AllWords, 5); len(found) != 1 || found[0].ID != "demo-a1" {
		t.Errorf("search: %v", found)
	}

	if a2 := get("demo-a2"); !slices.Equal(a2.Links, []Link{{WaitsFor, "demo-a1"}}) || a2.Revision != 1 {
		t.Errorf("blocks: %+v", a2)
	}
	// blocked → deferred; related, tracks and caused-by → related, once per
	// other ticket.
	a3 := get("demo-a3")
	if a3.Status != StatusDeferred || !slices.Equal(a3.Links, []Link{{DiscoveredFrom, "demo-a1"}, {Related, "demo-a2"}, {Related, "demo-a4"}}) {
		t.Errorf("a3: %+v", a3)
	}
	// A run's claim keeps its assignee, so its run is still found.
	if a4 := get("demo-a4"); a4.Status != StatusInProgress || a4.Assignee != "mola:run-7" {
		t.Errorf("a4: %+v", a4)
	}
	if c := get("demo-a4.1"); c.Status != StatusDeferred || c.DeferUntil != "2027-01-01T07:00:00Z" || !slices.Equal(c.Links, []Link{{Parent, "demo-a4"}}) {
		t.Errorf("child: %+v", c)
	}
	a5 := get("demo-a5")
	if a5.Type != "task" || a5.Status != StatusClosed || a5.ClosedAt != "2026-12-19T02:09:00Z" || a5.Revision != 2 {
		t.Errorf("a5: %+v", a5)
	}
	if n, _ := notes(t, s, "demo-a5"); !slices.Equal(n, []string{"Closed: Superseded by demo-a2"}) {
		t.Errorf("a5 notes: %q", n)
	}
	// bd's default close reason adds nothing.
	if a6 := get("demo-a6"); a6.Revision != 1 || a6.ClosedAt != "2026-12-19T02:09:30Z" {
		t.Errorf("a6: %+v", a6)
	}
	if a7 := get("demo-a7"); a7.Priority != 0 {
		t.Errorf("a7: %+v", a7)
	}
	// Routing sees approved, ready tickets: a1 and a7 (a7 isn't approved).
	ready, _ := s.Ready(ctx)
	var ids []string
	for _, r := range ready {
		ids = append(ids, r.ID)
	}
	if !slices.Equal(ids, []string{"demo-a7", "demo-a1"}) {
		t.Errorf("ready: %v", ids)
	}

	if sum.Tickets != 8 || sum.Events != 13 {
		t.Errorf("summary counts: %+v", sum)
	}
	var lines []string
	for _, m := range sum.Mapped {
		lines = append(lines, fmt.Sprintf("%s %s %s %d", m.What, m.From, m.To, m.N))
	}
	wantLines := []string{
		"status blocked deferred 1", "status closed closed 2", "status deferred deferred 1",
		"status in_progress in_progress 1", "status open open 3",
		"type bug bug 1", "type chore chore 1", "type decision task 1", "type epic epic 1",
		"type feature feature 1", "type task task 3",
		"link blocks waits_for 1", "link caused-by related 1", "link discovered-from discovered_from 1",
		"link parent-child parent 1", "link related related 1",
		"note close_reason note 1", "note comments note 2", "note design note 1", "note notes note 1",
	}
	if !slices.Equal(lines, wantLines) {
		t.Errorf("mapped:\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(wantLines, "\n"))
	}
	if len(sum.NotImported) != 1 || sum.NotImported["external_ref"] != 1 {
		t.Errorf("not imported: %v", sum.NotImported)
	}
}

func notes(t *testing.T, s *Store, id string) ([]string, error) {
	t.Helper()
	events, err := s.Events(t.Context(), id)
	var out []string
	for _, e := range events {
		var d struct{ Note string }
		if json.Unmarshal(e.Data, &d) == nil && d.Note != "" {
			out = append(out, d.Note)
		}
	}
	return out, err
}

// replaceLine changes the line of the fixture for id.
func replaceLine(t *testing.T, data []byte, id string, fn func(m map[string]any)) []byte {
	t.Helper()
	lines := bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
	for i, l := range lines {
		var m map[string]any
		if err := json.Unmarshal(l, &m); err != nil {
			t.Fatal(err)
		}
		if m["id"] != id {
			continue
		}
		fn(m)
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		lines[i] = b
	}
	return append(bytes.Join(lines, []byte("\n")), '\n')
}

func TestFromBeadsRefusals(t *testing.T) {
	data := bdExport(t)
	token := "ghp_" + strings.Repeat("a1B2", 9)
	set := func(id, field string, v any) []byte {
		return replaceLine(t, data, id, func(m map[string]any) { m[field] = v })
	}
	cases := []struct {
		name, want, defaultType string
		data                    []byte
	}{
		{"unknown type", "line 6: ticket demo-a5: unknown ticket type decision; pass -default-type task", "", data},
		{"bad default type", "unknown default type story", "story", data},
		{"unknown status", "ticket demo-a7: Beads status pinned has no native equivalent", "task", set("demo-a7", "status", "pinned")},
		{"invalid ID", "line 8: the ticket ID must be", "task", set("demo-a7", "id", "-demo")},
		{"ID with a slash", "the ticket ID must be", "task", set("demo-a7", "id", "demo/a7")},
		{"missing dependency", "ticket demo-a2: it links to demo-zz, which isn't among the tickets imported", "task",
			replaceLine(t, data, "demo-a2", func(m map[string]any) {
				m["dependencies"] = []any{map[string]any{"issue_id": "demo-a2", "depends_on_id": "demo-zz", "type": "blocks"}}
			})},
		{"cycle", "cycle", "task", replaceLine(t, data, "demo-a1", func(m map[string]any) {
			m["dependencies"] = []any{map[string]any{"issue_id": "demo-a1", "depends_on_id": "demo-a2", "type": "blocks"}}
		})},
		{"other ticket's dependency", "a dependency belongs to demo-a1", "task", replaceLine(t, data, "demo-a2", func(m map[string]any) {
			m["dependencies"] = []any{map[string]any{"issue_id": "demo-a1", "depends_on_id": "demo-a7", "type": "blocks"}}
		})},
		{"memory", "a memory record, not an issue", "task", set("demo-a7", "_type", "memory")},
		{"bad time", "created_at yesterday isn't an RFC 3339 time", "task", set("demo-a7", "created_at", "yesterday")},
		{"two-line title", "one line", "task", set("demo-a7", "title", "a\nb")},
		{"priority", "priority 9", "task", set("demo-a7", "priority", 9)},
		{"not JSON", "line 9: invalid character", "task", append(append([]byte{}, data...), "{oops\n"...)},
		{"secret title", "ticket demo-a1: title: refusing to import a likely secret", "task", set("demo-a1", "title", token)},
		{"secret description", "description: refusing", "task", set("demo-a1", "description", token)},
		{"secret design", "design: refusing", "task", set("demo-a1", "design", token)},
		{"secret acceptance", "acceptance_criteria: refusing", "task", set("demo-a1", "acceptance_criteria", token)},
		{"secret notes", "ticket demo-a1: notes: refusing to import a likely secret (", "task", set("demo-a1", "notes", "ok\nkey "+token)},
		{"secret assignee", "assignee: refusing", "task", set("demo-a1", "assignee", token)},
		{"secret creator", "created_by: refusing", "task", set("demo-a1", "created_by", token)},
		{"secret close reason", "close_reason: refusing", "task", set("demo-a5", "close_reason", token)},
		{"secret label", "a label: refusing", "task", set("demo-a1", "labels", []any{token})},
		{"secret comment", "comment 2: refusing", "task", replaceLine(t, data, "demo-a1", func(m map[string]any) {
			m["comments"].([]any)[1].(map[string]any)["text"] = token
		})},
		{"secret author", "comment 1 author: refusing", "task", replaceLine(t, data, "demo-a1", func(m map[string]any) {
			m["comments"].([]any)[0].(map[string]any)["author"] = token
		})},
		{"secret ID", "line 8: the ticket ID looks like a secret", "task", set("demo-a7", "id", token)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, _, err := FromBeads(options(), c.data, c.defaultType)
			if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), token) {
				t.Fatalf("want %q, got %v", c.want, err)
			}
		})
	}
}

// The real export's first line, as bd 1.4.0 wrote it, parses with nothing
// left out but the fields Mola has no place for.
func TestFromBeadsIgnoresCounts(t *testing.T) {
	line := `{"_type":"issue","id":"demo-orb","title":"Follow","status":"in_progress","priority":2,"issue_type":"task","assignee":"mola:run1","owner":"t@example.invalid","created_at":"2026-12-19T02:03:42Z","created_by":"t","updated_at":"2026-12-19T02:03:46Z","started_at":"2026-12-19T02:03:46Z","dependency_count":1,"dependent_count":0,"comment_count":0}`
	recs, sum, err := FromBeads(options(), []byte(line), "")
	if err != nil || len(recs) != 1 || len(sum.NotImported) != 0 {
		t.Fatal(recs, sum, err)
	}
}
