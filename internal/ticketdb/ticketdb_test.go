package ticketdb

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/secret"
	"github.com/mlloyd5/mola/internal/ticket"
)

var run1, run2 = Actor{Run: "r1"}, Actor{Run: "r2"}

// approved labels a ticket a run is to claim.
var approved = []string{"approved"}

func options() Options { return Options{Prefix: "mo", Secrets: secret.New(nil, nil)} }

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), ".mola", "tickets.db"), options())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func mustCreate(t *testing.T, s *Store, by Actor, n New) Ticket {
	t.Helper()
	tk, err := s.Create(t.Context(), by, n)
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

func rev(t Ticket) string { return strconv.FormatInt(t.Revision, 10) }

func ptr[T any](v T) *T { return &v }

// snapshot is everything stored, so a refused write can be shown to have
// written nothing.
func snapshot(t *testing.T, s *Store) string {
	t.Helper()
	var parts [5]string
	if err := s.db.QueryRow(`SELECT
		(SELECT json_group_array(json_array(id, title, description, acceptance, type, priority, status, assignee,
			defer_until, revision, created_by, created_at, updated_at, closed_at)) FROM tickets),
		(SELECT json_group_array(json_array(ticket_id, label)) FROM ticket_labels),
		(SELECT json_group_array(json_array(ticket_id, other_id, kind)) FROM ticket_links),
		(SELECT json_group_array(json_array(seq, ticket_id, revision, at, actor, kind, data)) FROM ticket_events),
		(SELECT json_group_array(json_array(ticket_id, field, body)) FROM ticket_search)`).Scan(&parts[0], &parts[1], &parts[2], &parts[3], &parts[4]); err != nil {
		t.Fatal(err)
	}
	return strings.Join(parts[:], "\n")
}

func TestOpen(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), ".mola")
	path := filepath.Join(dir, "tickets.db")
	s, err := Open(path, options())
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]os.FileMode{dir: 0o700 | os.ModeDir, path: 0o600} {
		if fi, err := os.Stat(p); err != nil || fi.Mode() != want {
			t.Errorf("%s: %v %v, want %v", p, fi.Mode(), err, want)
		}
	}
	var v int
	var schema string
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != 1 {
		t.Fatal("user_version", v, err)
	}
	if err := s.db.QueryRow(`SELECT group_concat(sql, ';') FROM sqlite_master`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	a := mustCreate(t, s, Operator, New{Title: "keep me"})
	s.Close()

	s, err = Open(path, options())
	if err != nil {
		t.Fatal(err)
	}
	var again string
	if err := s.db.QueryRow(`SELECT group_concat(sql, ';') FROM sqlite_master`).Scan(&again); err != nil || again != schema {
		t.Fatal("reopening changed the schema:", err)
	}
	if got, err := s.Get(ctx, a.ID); err != nil || got.Revision != 1 || got.Title != "keep me" {
		t.Fatal("reopening changed the ticket:", got, err)
	}
	if _, err := s.db.Exec(`PRAGMA user_version = 2`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := Open(path, options()); err == nil || !strings.Contains(err.Error(), "schema version 2") {
		t.Fatal("opened a newer schema:", err)
	}

	if _, err := Open(path, Options{Prefix: "Mo"}); err == nil {
		t.Fatal("accepted an uppercase prefix")
	}

	other := filepath.Join(t.TempDir(), "other.db")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE tickets(id TEXT)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err := Open(other, options()); err == nil || !strings.Contains(err.Error(), "isn't a ticket store") {
		t.Fatal("opened a database with other tables:", err)
	}
	if !regexp.MustCompile(`^mo-[0-9a-z]{4}$`).MatchString(a.ID) {
		t.Fatal("ID", a.ID)
	}
}

func TestOpenExisting(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".mola")
	path := filepath.Join(dir, "tickets.db")
	if _, err := OpenExisting(path, options()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("missing file:", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("OpenExisting created", dir)
	}
	s, err := Open(path, options())
	if err != nil {
		t.Fatal(err)
	}
	a := mustCreate(t, s, Operator, New{Title: "a"})
	s.Close()
	s, err = OpenExisting(path, options())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got, err := s.Get(t.Context(), a.ID); err != nil || got.Title != "a" {
		t.Fatal(got, err)
	}
}

// TestOpenPathCharacters opens stores in directories whose names SQLite would
// otherwise read as URI syntax, and checks the tickets land in tickets.db.
// A process that can't write the state directory, such as an agent in a
// sandbox, is told so: SQLite says only "unable to open database file".
func TestStateDirNotWritable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	dir := filepath.Join(t.TempDir(), ".mola")
	path := filepath.Join(dir, "tickets.db")
	s, err := Open(path, options())
	if err != nil {
		t.Fatal(err)
	}
	a := mustCreate(t, s, Operator, New{Title: "a"})
	s.Close()
	chmod := func(p string, mode os.FileMode) {
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	const want = "needs write access to the state directory"
	chmod(dir, 0o500)
	defer os.Chmod(dir, 0o700)
	if s, err := OpenExisting(path, options()); err == nil {
		s.Close()
		t.Error("opened")
	} else if !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "tickets.db") {
		t.Error("open:", err)
	}
	chmod(dir, 0o700)
	chmod(path, 0o400)
	s, err = OpenExisting(path, options())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Create(t.Context(), Operator, New{Title: "b"}); err == nil || !strings.Contains(err.Error(), want) {
		t.Error("create:", err)
	}
	if _, err := s.Note(t.Context(), Operator, a.ID, "b"); err == nil || !strings.Contains(err.Error(), want) {
		t.Error("note:", err)
	}
}

func TestOpenPathCharacters(t *testing.T) {
	for _, name := range []string{"proj #2", "what?", "100%41", "a%3fb"} {
		dir := filepath.Join(t.TempDir(), name)
		path := filepath.Join(dir, "tickets.db")
		s, err := Open(path, options())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		mustCreate(t, s, Operator, New{Title: "a"})
		s.Close()
		entries, _ := os.ReadDir(filepath.Dir(dir))
		if len(entries) != 1 {
			t.Errorf("%s: stray files beside the project: %v", name, entries)
		}
		if fi, err := os.Stat(path); err != nil || fi.Size() == 0 || fi.Mode() != 0o600 {
			t.Errorf("%s: %v %v", name, fi, err)
		}
	}
}

// TestConcurrentFirstOpen has several handles open a file that doesn't exist
// yet. One of them switches it to WAL while the others' first statements find
// it locked, which SQLite fails without waiting.
func TestConcurrentFirstOpen(t *testing.T) {
	for range 20 {
		path := filepath.Join(t.TempDir(), "tickets.db")
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				s, err := Open(path, options())
				if err != nil {
					t.Error(err)
					return
				}
				defer s.Close()
				if _, err := s.Create(t.Context(), Operator, New{Title: "a"}); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
	}
}

func TestBusy(t *testing.T) {
	defer func(d time.Duration) { busyTimeout = d }(busyTimeout)
	busyTimeout = 100 * time.Millisecond
	path := filepath.Join(t.TempDir(), "tickets.db")
	holder, other := openAt(t, path), openAt(t, path)
	a := mustCreate(t, holder, Operator, New{Title: "a"})
	tx, err := holder.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	start := time.Now()
	if _, err := other.Note(t.Context(), Operator, a.ID, "waits"); !errors.Is(err, ErrBusy) {
		t.Fatal("note behind a held lock:", err)
	}
	if _, err := other.Create(t.Context(), Operator, New{Title: "b"}); !errors.Is(err, ErrBusy) {
		t.Fatal("create behind a held lock:", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatal("waited", d)
	}
	tx.Rollback()
	if _, err := other.Note(t.Context(), Operator, a.ID, "now free"); err != nil {
		t.Fatal(err)
	}
}

func openAt(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path, options())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestDefaultPrefix(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "tickets.db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if a := mustCreate(t, s, Operator, New{Title: "x"}); !strings.HasPrefix(a.ID, "t-") {
		t.Fatal(a.ID)
	}
}

// claimAll has every runner claim id at rev at once and returns how many won.
func claimAll(t *testing.T, stores []*Store, perStore int, id, rev string) int {
	var mu sync.Mutex
	var wg sync.WaitGroup
	won := 0
	for i, s := range stores {
		for j := range perStore {
			wg.Go(func() {
				_, err := s.Claim(t.Context(), Actor{Run: fmt.Sprintf("r%d-%d", i, j)}, id, rev)
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err == nil:
					won++
				case !errors.Is(err, ticket.ErrChanged):
					t.Error(err)
				}
			})
		}
	}
	wg.Wait()
	return won
}

func TestClaimOneWinner(t *testing.T) {
	t.Run("goroutines", func(t *testing.T) {
		s := openTest(t)
		a := mustCreate(t, s, Operator, New{Title: "contended", Labels: approved})
		if won := claimAll(t, []*Store{s}, 16, a.ID, rev(a)); won != 1 {
			t.Fatal("winners:", won)
		}
	})
	t.Run("handles", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "tickets.db")
		var stores []*Store
		for range 4 {
			s, err := Open(path, options())
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			stores = append(stores, s)
		}
		a := mustCreate(t, stores[0], Operator, New{Title: "contended", Labels: approved})
		if won := claimAll(t, stores, 4, a.ID, rev(a)); won != 1 {
			t.Fatal("winners:", won)
		}
		got, err := stores[3].Get(t.Context(), a.ID)
		if err != nil || got.Revision != 2 || got.Status != StatusInProgress {
			t.Fatal(got, err)
		}
	})
}

// TestClaimProcesses claims from separate processes, each running
// TestClaimHelper.
func TestClaimProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tickets.db")
	s, err := Open(path, options())
	if err != nil {
		t.Fatal(err)
	}
	a := mustCreate(t, s, Operator, New{Title: "contended", Labels: approved})
	s.Close()
	var cmds []*exec.Cmd
	var outs []*strings.Builder
	for i := range 4 {
		cmd := exec.Command(os.Args[0], "-test.run=^TestClaimHelper$", "-test.count=1")
		cmd.Env = append(os.Environ(), "TICKETDB_CLAIM="+strings.Join([]string{path, a.ID, rev(a), fmt.Sprint("p", i)}, "|"))
		out := &strings.Builder{}
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds, outs = append(cmds, cmd), append(outs, out)
	}
	won := 0
	for i, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatal(err, outs[i])
		}
		switch {
		case strings.Contains(outs[i].String(), "claim: won"):
			won++
		case !strings.Contains(outs[i].String(), "claim: changed"):
			t.Fatal(outs[i])
		}
	}
	if won != 1 {
		t.Fatal("winners:", won)
	}
}

func TestClaimHelper(t *testing.T) {
	arg := os.Getenv("TICKETDB_CLAIM")
	if arg == "" {
		t.Skip("run by TestClaimProcesses")
	}
	f := strings.Split(arg, "|")
	s, err := Open(f[0], options())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, err = s.Claim(t.Context(), Actor{Run: f[3]}, f[1], f[2])
	switch {
	case err == nil:
		fmt.Println("claim: won")
	case errors.Is(err, ticket.ErrChanged):
		fmt.Println("claim: changed")
	default:
		t.Fatal(err)
	}
}

func TestClaimRefused(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	blocker := mustCreate(t, s, Operator, New{Title: "blocker"})
	blocked := mustCreate(t, s, Operator, New{Title: "blocked", Links: []Link{{WaitsFor, blocker.ID}}, Labels: approved})
	deferred := mustCreate(t, s, Operator, New{Title: "deferred"})
	deferred, _ = s.Defer(ctx, Operator, deferred.ID, ticket.Guard{}, "")
	later := mustCreate(t, s, Operator, New{Title: "later"})
	later, _ = s.Defer(ctx, Operator, later.ID, ticket.Guard{}, "2999-01-01T00:00:00Z")
	stale := mustCreate(t, s, Operator, New{Title: "stale"})
	if _, err := s.Note(ctx, Operator, stale.ID, "moves the revision"); err != nil {
		t.Fatal(err)
	}
	taken := mustCreate(t, s, Operator, New{Title: "taken", Labels: approved})
	taken, err := s.Claim(ctx, run1, taken.ID, rev(taken))
	if err != nil {
		t.Fatal(err)
	}

	before := snapshot(t, s)
	for name, c := range map[string]struct {
		t   Ticket
		rev string
	}{
		"blocked": {blocked, rev(blocked)}, "deferred": {deferred, rev(deferred)},
		"deferred until": {later, rev(later)}, "assigned": {taken, rev(taken)},
		"another revision": {stale, rev(stale)}, "not a number": {blocker, "x"},
	} {
		if _, err := s.Claim(ctx, run2, c.t.ID, c.rev); !errors.Is(err, ticket.ErrChanged) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := s.Claim(ctx, run2, "mo-none", "1"); err == nil || !strings.Contains(err.Error(), "no ticket mo-none") {
		t.Error("missing ticket:", err)
	}
	if _, err := s.Claim(ctx, Operator, blocker.ID, rev(blocker)); err == nil || errors.Is(err, ticket.ErrChanged) {
		t.Error("operator claimed:", err)
	}
	if _, err := s.Claim(ctx, run1, blocker.ID, rev(blocker)); err == nil || !strings.Contains(err.Error(), "already claimed") {
		t.Error("a run claimed twice:", err)
	}
	// Reading again wouldn't help, so this isn't ErrChanged.
	if _, err := s.Claim(ctx, run2, blocker.ID, rev(blocker)); err == nil || errors.Is(err, ticket.ErrChanged) || !strings.Contains(err.Error(), "isn't approved") {
		t.Error("an unapproved ticket was claimed:", err)
	}
	if after := snapshot(t, s); after != before {
		t.Fatal("a refused claim wrote:\n", before, "\n", after)
	}

	// Closing the blocker makes the same revision claimable.
	if _, err := s.CloseTicket(ctx, Operator, blocker.ID, ticket.Guard{}, false, ""); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Claim(ctx, run2, blocked.ID, rev(blocked)); err != nil || got.Assignee != "mola:r2" || got.Revision != blocked.Revision+1 {
		t.Fatal(got, err)
	}
}

func TestEveryChangeMovesRevision(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	a := mustCreate(t, s, Operator, New{Title: "a", Labels: approved})
	b := mustCreate(t, s, Operator, New{Title: "b"})
	none := ticket.Guard{}
	steps := []struct {
		kind string
		do   func() (Ticket, error)
	}{
		{"edit", func() (Ticket, error) { return s.Edit(ctx, Operator, a.ID, none, Edit{Title: ptr("a2")}) }},
		{"label", func() (Ticket, error) { return s.AddLabel(ctx, Operator, a.ID, "ui", none) }},
		{"unlabel", func() (Ticket, error) { return s.RemoveLabel(ctx, Operator, a.ID, "ui", none) }},
		{"link", func() (Ticket, error) { return s.Link(ctx, Operator, a.ID, Related, b.ID, none) }},
		{"unlink", func() (Ticket, error) { return s.Unlink(ctx, Operator, a.ID, Related, b.ID, none) }},
		{"defer", func() (Ticket, error) { return s.Defer(ctx, Operator, a.ID, none, "2020-01-01T00:00:00+01:00") }},
		{"defer", func() (Ticket, error) { return s.Defer(ctx, Operator, a.ID, none, "") }},
		{"reopen", func() (Ticket, error) { return s.Reopen(ctx, Operator, a.ID, none) }},
		{"claim", func() (Ticket, error) {
			now, _ := s.Get(ctx, a.ID)
			return s.Claim(ctx, run1, a.ID, rev(now))
		}},
		{"note", func() (Ticket, error) { return s.Note(ctx, run1, a.ID, "tried x") }},
		{"release", func() (Ticket, error) { return s.Release(ctx, run1, a.ID, none) }},
		{"close", func() (Ticket, error) { return s.CloseTicket(ctx, Operator, a.ID, none, false, "done") }},
		{"reopen", func() (Ticket, error) { return s.Reopen(ctx, Operator, a.ID, none) }},
	}
	for i, step := range steps {
		before, _ := s.Get(ctx, a.ID)
		got, err := step.do()
		if err != nil {
			t.Fatalf("%d %s: %v", i, step.kind, err)
		}
		stored, _ := s.Get(ctx, a.ID)
		events, _ := s.Events(ctx, a.ID)
		last := events[len(events)-1]
		if stored.Revision != before.Revision+1 || got.Revision != stored.Revision || len(events) != int(stored.Revision) ||
			last.Kind != step.kind || last.Revision != stored.Revision || last.Actor == "" {
			t.Fatalf("%d %s: revision %d -> %d, %d events, last %+v", i, step.kind, before.Revision, stored.Revision, len(events), last)
		}
	}
	if got, _ := s.Get(ctx, b.ID); got.Revision != 1 {
		t.Fatal("a link moved the other ticket:", got.Revision)
	}
	events, _ := s.Events(ctx, a.ID)
	for i, want := range map[int]string{
		0: `"title":"a"`, 1: `{"title":"a2"}`, 2: `{"label":"ui"}`, 4: `{"kind":"related","other":"` + b.ID + `"}`,
		6: `{"until":"2019-12-31T23:00:00Z"}`, 9: `{"owner":"mola:r1"}`, 10: `{"note":"tried x"}`, 11: `{"from":"mola:r1"}`, 12: `{"note":"done"}`,
	} {
		if !strings.Contains(string(events[i].Data), want) {
			t.Errorf("event %d %s: %s, want %s", i, events[i].Kind, events[i].Data, want)
		}
	}
	if events[10].Actor != "mola:r1" || events[12].Actor != "operator" {
		t.Error("actors:", events[10].Actor, events[12].Actor)
	}
}

func TestNoopWritesNothing(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	a := mustCreate(t, s, Operator, New{Title: "a", Labels: []string{"x"}})
	b := mustCreate(t, s, Operator, New{Title: "b"})
	if _, err := s.Link(ctx, Operator, a.ID, Related, b.ID, ticket.Guard{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Defer(ctx, Operator, b.ID, ticket.Guard{}, "2999-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, s)
	for _, err := range []error{
		second(s.AddLabel(ctx, Operator, a.ID, "x", ticket.Guard{})),
		second(s.RemoveLabel(ctx, Operator, a.ID, "y", ticket.Guard{})),
		second(s.Edit(ctx, Operator, a.ID, ticket.Guard{}, Edit{Title: ptr("a")})),
		second(s.Link(ctx, Operator, a.ID, Related, b.ID, ticket.Guard{})),
		second(s.Unlink(ctx, Operator, a.ID, WaitsFor, b.ID, ticket.Guard{})),
		second(s.Defer(ctx, Operator, b.ID, ticket.Guard{}, "2999-01-01T01:00:00+01:00")),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if after := snapshot(t, s); after != before {
		t.Fatal("a no-op wrote:\n", before, "\n", after)
	}
}

func second[T any](_ T, err error) error { return err }

func third[T, U any](_ T, _ U, err error) error { return err }

func TestFailedGuardWritesNothing(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	a := mustCreate(t, s, Operator, New{Title: "searchable", Description: "first"})
	open, someone := StatusOpen, "someone"
	before := snapshot(t, s)
	for name, g := range map[string]ticket.Guard{
		"revision": {Revision: "7"}, "not a number": {Revision: "abc"},
		"status": {Status: ptr(StatusClosed)}, "assignee": {Assignee: &someone},
		"one of three": {Revision: rev(a), Status: &open, Assignee: &someone},
	} {
		for op, err := range map[string]error{
			"edit":  second(s.Edit(ctx, Operator, a.ID, g, Edit{Title: ptr("changed"), Description: ptr("second")})),
			"label": second(s.AddLabel(ctx, Operator, a.ID, "approved", g)),
			"close": second(s.CloseTicket(ctx, Operator, a.ID, g, false, "a note")),
		} {
			if !errors.Is(err, ticket.ErrChanged) {
				t.Errorf("%s guard, %s: %v", name, op, err)
			}
		}
	}
	if after := snapshot(t, s); after != before {
		t.Fatal("a failed guard wrote:\n", before, "\n", after)
	}
	none := ""
	if _, err := s.Edit(ctx, Operator, a.ID, ticket.Guard{Revision: rev(a), Status: &open, Assignee: &none}, Edit{Title: ptr("changed")}); err != nil {
		t.Fatal("a guard that holds:", err)
	}
	if _, err := s.Edit(ctx, Operator, "mo-none", ticket.Guard{}, Edit{Title: ptr("x")}); err == nil || errors.Is(err, ticket.ErrChanged) {
		t.Fatal("missing ticket:", err)
	}
}

func TestSecretsRefused(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	a := mustCreate(t, s, Operator, New{Title: "a", Labels: approved})
	a, _ = s.Claim(ctx, run1, a.ID, rev(a))
	key := "ghp_" + strings.Repeat("aB3d", 9)
	before := snapshot(t, s)
	for name, err := range map[string]error{
		"title":       second(s.Create(ctx, Operator, New{Title: "leak " + key})),
		"description": second(s.Create(ctx, Operator, New{Title: "ok", Description: "line one\nleak " + key})),
		"new label":   second(s.Create(ctx, Operator, New{Title: "ok", Labels: []string{key}})),
		"label":       second(s.AddLabel(ctx, Operator, a.ID, key, ticket.Guard{})),
		"note":        second(s.Note(ctx, run1, a.ID, "found "+key)),
		"edit":        second(s.Edit(ctx, Operator, a.ID, ticket.Guard{}, Edit{Acceptance: ptr(key)})),
		"close note":  second(s.CloseTicket(ctx, Operator, a.ID, ticket.Guard{}, false, key)),
		"run creates": second(s.Create(ctx, Actor{Run: key}, New{Title: "ok"})),
		"run notes":   second(s.Note(ctx, Actor{Run: key}, a.ID, "ok")),
	} {
		if err == nil || !strings.Contains(err.Error(), "github-token") || strings.Contains(err.Error(), key) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Arguments that are never stored aren't scanned, so errors leave them out.
	for name, err := range map[string]error{
		"id":          second(s.Note(ctx, Operator, "fix "+key, "text")),
		"bare id":     second(s.Get(ctx, key)),
		"link target": second(s.Link(ctx, Operator, a.ID, Related, key, ticket.Guard{})),
		"type":        second(s.Create(ctx, Operator, New{Title: "ok", Type: key})),
		"link kind":   second(s.Link(ctx, Operator, a.ID, key, a.ID+"x", ticket.Guard{})),
		"defer date":  second(s.Defer(ctx, Operator, a.ID, ticket.Guard{}, key)),
	} {
		if err == nil || strings.Contains(err.Error(), key) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := s.Get(ctx, "mo-none"); err == nil || err.Error() != "no ticket mo-none" {
		t.Error("a plain ID is still named:", err)
	}
	if after := snapshot(t, s); after != before {
		t.Fatal("a secret was stored:\n", after)
	}
	_, err := s.Create(ctx, Operator, New{Title: "ok", Description: "line one\nleak " + key})
	if err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatal("line:", err)
	}
}

func TestLinks(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	a := mustCreate(t, s, Operator, New{Title: "a"})
	b := mustCreate(t, s, Operator, New{Title: "b"})
	c := mustCreate(t, s, Operator, New{Title: "c"})
	none := ticket.Guard{}
	for _, l := range [][2]string{{a.ID, b.ID}, {b.ID, c.ID}} {
		if _, err := s.Link(ctx, Operator, l[0], WaitsFor, l[1], none); err != nil {
			t.Fatal(err)
		}
	}
	before := snapshot(t, s)
	if _, err := s.Link(ctx, Operator, c.ID, WaitsFor, a.ID, none); err == nil || !strings.Contains(err.Error(), "already waits for") {
		t.Fatal("cycle:", err)
	}
	if _, err := s.Link(ctx, Operator, b.ID, WaitsFor, a.ID, none); err == nil {
		t.Fatal("two-ticket cycle")
	}
	if _, err := s.Link(ctx, Operator, a.ID, WaitsFor, a.ID, none); err == nil {
		t.Fatal("self link")
	}
	if _, err := s.Link(ctx, Operator, a.ID, Related, "mo-none", none); err == nil {
		t.Fatal("link to nothing")
	}
	if _, err := s.Link(ctx, Operator, a.ID, "blocks", b.ID, none); err == nil {
		t.Fatal("unknown kind")
	}
	if after := snapshot(t, s); after != before {
		t.Fatal("a refused link wrote")
	}
	// Each kind is judged alone, and related links may go round.
	for _, l := range []Link{{Related, a.ID}, {Parent, a.ID}} {
		if _, err := s.Link(ctx, Operator, c.ID, l.Kind, l.Other, none); err != nil {
			t.Fatal(err)
		}
	}
	// Two tickets that are each other's parent could never be closed.
	if _, err := s.Link(ctx, Operator, a.ID, Parent, c.ID, none); err == nil || !strings.Contains(err.Error(), c.ID+" is already part of "+a.ID) {
		t.Fatal("parent cycle:", err)
	}
}

func TestCloseWithChildren(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	epic := mustCreate(t, s, Operator, New{Title: "epic", Type: "epic"})
	child := mustCreate(t, s, Operator, New{Title: "child", Links: []Link{{Parent, epic.ID}}})
	if _, err := s.CloseTicket(ctx, Operator, epic.ID, ticket.Guard{}, false, ""); err == nil || !strings.Contains(err.Error(), "1 open child ticket;") {
		t.Fatal("closed with an open child:", err)
	}
	got, err := s.CloseTicket(ctx, Operator, epic.ID, ticket.Guard{}, true, "")
	if err != nil || got.Status != StatusClosed || got.ClosedAt == "" {
		t.Fatal("forced:", got, err)
	}
	if _, err := s.CloseTicket(ctx, Operator, epic.ID, ticket.Guard{}, true, ""); err == nil {
		t.Fatal("closed twice")
	}
	if got, _ := s.Reopen(ctx, Operator, epic.ID, ticket.Guard{}); got.Status != StatusOpen || got.ClosedAt != "" {
		t.Fatal("reopen:", got)
	}
	var oc *OpenChildrenError
	if _, err := s.CloseTicket(ctx, Operator, epic.ID, ticket.Guard{}, false, ""); !errors.As(err, &oc) || oc.ID != epic.ID || oc.Open != 1 {
		t.Fatal("not an OpenChildrenError:", err)
	}
	if _, err := s.CloseTicket(ctx, Operator, child.ID, ticket.Guard{}, false, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CloseTicket(ctx, Operator, epic.ID, ticket.Guard{}, false, ""); err != nil {
		t.Fatal("closed children still block:", err)
	}

	// Reopening forgets a defer date, so the ticket is ready again.
	later := mustCreate(t, s, Operator, New{Title: "later"})
	for _, until := range []string{"2999-01-01T00:00:00Z", ""} {
		if _, err := s.Defer(ctx, Operator, later.ID, ticket.Guard{}, until); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.Reopen(ctx, Operator, later.ID, ticket.Guard{}); err != nil || got.Status != StatusOpen || got.DeferUntil != "" {
		t.Fatal("reopen kept the defer date:", got, err)
	}
	if ready, _ := s.Ready(ctx); !slices.ContainsFunc(ready, func(r Ticket) bool { return r.ID == later.ID }) {
		t.Fatal("reopened ticket isn't ready")
	}
	// So does reopening one that only waits for a date, which stays open.
	if _, err := s.Defer(ctx, Operator, later.ID, ticket.Guard{}, "2999-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Reopen(ctx, Operator, later.ID, ticket.Guard{}); err != nil || got.Status != StatusOpen || got.DeferUntil != "" {
		t.Fatal("reopen didn't end the wait:", got, err)
	}
	if ready, _ := s.Ready(ctx); !slices.ContainsFunc(ready, func(r Ticket) bool { return r.ID == later.ID }) {
		t.Fatal("reopened ticket isn't ready")
	}
	// A date that has passed leaves nothing to end, and a new revision would
	// be new work.
	if _, err := s.Defer(ctx, Operator, later.ID, ticket.Guard{}, "2000-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reopen(ctx, Operator, later.ID, ticket.Guard{}); err == nil {
		t.Fatal("reopened an open ticket that waits for nothing")
	}
}

func TestReady(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	none := ticket.Guard{}
	mustCreate(t, s, Operator, New{Title: "p1", Priority: ptr(1)})
	mustCreate(t, s, Operator, New{Title: "p0", Priority: ptr(0)})
	blocker := mustCreate(t, s, Operator, New{Title: "blocker", Priority: ptr(4)})
	mustCreate(t, s, Operator, New{Title: "blocked", Links: []Link{{WaitsFor, blocker.ID}}})
	deferred := mustCreate(t, s, Operator, New{Title: "deferred"})
	s.Defer(ctx, Operator, deferred.ID, none, "")
	later := mustCreate(t, s, Operator, New{Title: "later"})
	s.Defer(ctx, Operator, later.ID, none, "2999-01-01T00:00:00Z")
	past := mustCreate(t, s, Operator, New{Title: "past", Priority: ptr(3)})
	s.Defer(ctx, Operator, past.ID, none, "2000-01-01T00:00:00Z")
	claimed := mustCreate(t, s, Operator, New{Title: "claimed", Labels: approved})
	s.Claim(ctx, run1, claimed.ID, rev(claimed))
	closed := mustCreate(t, s, Operator, New{Title: "closed"})
	s.CloseTicket(ctx, Operator, closed.ID, none, false, "")

	titles := func() []string {
		ts, err := s.Ready(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, tk := range ts {
			out = append(out, tk.Title)
		}
		return out
	}
	if got := titles(); !slices.Equal(got, []string{"p0", "p1", "past", "blocker"}) {
		t.Fatal("ready:", got)
	}
	s.CloseTicket(ctx, Operator, blocker.ID, none, false, "")
	if got := titles(); !slices.Equal(got, []string{"p0", "p1", "blocked", "past"}) {
		t.Fatal("ready after the blocker closed:", got)
	}
}

// Times are to the second, so tickets filed together share one; they still
// run in the order they were filed.
func TestReadyKeepsFilingOrder(t *testing.T) {
	s := openTest(t)
	var want []string
	for i := range 12 {
		want = append(want, mustCreate(t, s, Operator, New{Title: fmt.Sprint(i)}).ID)
	}
	if _, err := s.db.Exec(`UPDATE tickets SET created_at = '2026-12-01T00:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	if got := readyIDs(t, s); !slices.Equal(got, want) {
		t.Fatal(got, want)
	}
}

func TestRunRules(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	none := ticket.Guard{}
	mine := mustCreate(t, s, Operator, New{Title: "mine", Labels: approved})
	other := mustCreate(t, s, Operator, New{Title: "other"})
	theirs := mustCreate(t, s, Operator, New{Title: "theirs", Labels: approved})
	theirs, _ = s.Claim(ctx, run2, theirs.ID, rev(theirs))
	mine, err := s.Claim(ctx, run1, mine.ID, rev(mine))
	if err != nil {
		t.Fatal(err)
	}

	before := snapshot(t, s)
	for name, err := range map[string]error{
		"claim unapproved": second(s.Claim(ctx, Actor{Run: "r3"}, other.ID, rev(other))),
		"claim twice":      second(s.Claim(ctx, run1, other.ID, rev(other))),
		"edit":             second(s.Edit(ctx, run1, mine.ID, none, Edit{Description: ptr("easier")})),
		"label":            second(s.AddLabel(ctx, run1, mine.ID, "x", none)),
		"approve":          second(s.AddLabel(ctx, run1, other.ID, "approved", none)),
		"unlabel":          second(s.RemoveLabel(ctx, run1, mine.ID, "x", none)),
		"close":            second(s.CloseTicket(ctx, run1, mine.ID, none, false, "")),
		"reopen":           second(s.Reopen(ctx, run1, mine.ID, none)),
		"defer":            second(s.Defer(ctx, run1, other.ID, none, "")),
		"unlink":           second(s.Unlink(ctx, run1, mine.ID, Related, other.ID, none)),
		"note another":     second(s.Note(ctx, run1, other.ID, "hi")),
		"note theirs":      second(s.Note(ctx, run1, theirs.ID, "hi")),
		"release theirs":   second(s.Release(ctx, run1, theirs.ID, none)),
		"link another":     second(s.Link(ctx, run1, other.ID, Related, mine.ID, none)),
		"parent link":      second(s.Link(ctx, run1, mine.ID, Parent, other.ID, none)),
		"create parent":    second(s.Create(ctx, run1, New{Title: "n", Links: []Link{{Parent, other.ID}}})),
		"create approved":  second(s.Create(ctx, run1, New{Title: "n", Labels: []string{"approved"}})),
		"close filed":      third(s.CloseFiled(ctx, run1, []Ticket{other}, "")),
	} {
		if err == nil || errors.Is(err, ticket.ErrChanged) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if after := snapshot(t, s); after != before {
		t.Fatal("a refused run write was stored:\n", before, "\n", after)
	}

	found := mustCreate(t, s, run1, New{Title: "found", Labels: []string{"bug"}})
	if found.CreatedBy != "mola:r1" || !slices.Equal(found.Links, []Link{{DiscoveredFrom, mine.ID}}) {
		t.Fatal("found:", found)
	}
	for _, step := range []error{
		second(s.Note(ctx, run1, mine.ID, "progress")),
		second(s.Link(ctx, run1, mine.ID, WaitsFor, other.ID, none)),
		second(s.Link(ctx, run1, found.ID, Related, other.ID, none)),
		second(s.Link(ctx, run1, found.ID, WaitsFor, mine.ID, none)),
		second(s.Release(ctx, run1, mine.ID, none)),
	} {
		if step != nil {
			t.Fatal(step)
		}
	}
	if _, err := s.Note(ctx, run1, mine.ID, "after release"); err == nil {
		t.Fatal("noted a released ticket")
	}
	other, _ = s.Get(ctx, other.ID)
	if _, err := s.Claim(ctx, run1, other.ID, rev(other)); err == nil || !strings.Contains(err.Error(), "already claimed") {
		t.Fatal("claimed again after releasing:", err)
	}
	if got, _ := s.Get(ctx, other.ID); got.Revision != other.Revision {
		t.Fatal("a run's link moved the other ticket")
	}
}

func TestCreate(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	a := mustCreate(t, s, Operator, New{Title: "a", Labels: []string{"z", "approved", "z"}, Type: "bug"})
	if !slices.Equal(a.Labels, []string{"approved", "z"}) || a.Type != "bug" || a.Priority != 2 || a.CreatedBy != "operator" || a.Revision != 1 {
		t.Fatal(a)
	}
	if got, _ := s.Get(ctx, a.ID); !slices.Equal(got.Labels, a.Labels) || got.CreatedAt != a.CreatedAt {
		t.Fatal("stored:", got, a)
	}
	// A run with no claim, or with an explicit discovered_from, gets no extra link.
	if n := mustCreate(t, s, run1, New{Title: "n"}); len(n.Links) != 0 {
		t.Fatal(n.Links)
	}
	a, _ = s.Claim(ctx, run2, a.ID, "1")
	b := mustCreate(t, s, Operator, New{Title: "b"})
	if n := mustCreate(t, s, run2, New{Title: "n", Links: []Link{{DiscoveredFrom, b.ID}}}); !slices.Equal(n.Links, []Link{{DiscoveredFrom, b.ID}}) {
		t.Fatal(n.Links)
	}
	before := snapshot(t, s)
	for _, n := range []New{{}, {Title: "x", Type: "story"}, {Title: "x", Priority: ptr(5)}, {Title: "x", Links: []Link{{WaitsFor, "mo-none"}}},
		{Title: "two\nlines"}, {Title: "nul\x00"}, {Title: "bidi \u202e"}, {Title: "sep \u2028"}} {
		if _, err := s.Create(ctx, Operator, n); err == nil {
			t.Errorf("created %q", n.Title)
		}
		if err := CheckNew(options(), Operator, n); (err == nil) != (len(n.Links) > 0) {
			t.Errorf("CheckNew %q: %v", n.Title, err)
		}
	}
	if _, err := s.Edit(ctx, Operator, b.ID, ticket.Guard{}, Edit{Title: ptr("a\tb")}); err == nil {
		t.Error("edited in a tab")
	}
	if after := snapshot(t, s); after != before {
		t.Fatal("a refused create wrote")
	}
}

// TestCreateBlocks links each -blocks ticket in the create's transaction,
// so a missing or refused one leaves nothing behind.
func TestCreateBlocks(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	x := mustCreate(t, s, Operator, New{Title: "x"})
	y := mustCreate(t, s, Operator, New{Title: "y"})
	n := mustCreate(t, s, Operator, New{Title: "n", Blocks: []string{x.ID, y.ID, x.ID}})
	for _, o := range []Ticket{x, y} {
		got, _ := s.Get(ctx, o.ID)
		if got.Revision != 2 || !slices.Equal(got.Links, []Link{{WaitsFor, n.ID}}) {
			t.Fatal(got)
		}
		if events, _ := s.Events(ctx, o.ID); events[1].Kind != "link" || events[1].Actor != "operator" {
			t.Fatal(events)
		}
	}
	mine := mustCreate(t, s, run1, New{Title: "mine"})
	before := snapshot(t, s)
	for name, n := range map[string]New{
		"missing":       {Title: "orphan", Blocks: []string{x.ID, "mo-zzzz"}},
		"cycle":         {Title: "loop", Links: []Link{{WaitsFor, x.ID}}, Blocks: []string{x.ID}},
		"not the run's": {Title: "theirs", Blocks: []string{x.ID}},
	} {
		by := Operator
		if name == "not the run's" {
			by = run1
		}
		if _, err := s.Create(ctx, by, n); err == nil {
			t.Error(name)
		}
	}
	if after := snapshot(t, s); after != before {
		t.Fatal("a refused create wrote:\n", before, "\n", after)
	}
	mustCreate(t, s, run1, New{Title: "found", Blocks: []string{mine.ID}})
}

func TestSearch(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	a := mustCreate(t, s, Operator, New{Title: "Running the parser fails", Description: "see mo-3f9k"})
	b := mustCreate(t, s, Operator, New{Title: "Parser docs", Acceptance: "mentions parsers"})
	c := mustCreate(t, s, Operator, New{Title: "Login fails", Description: "timeout talking to the server"})
	if _, err := s.Note(ctx, Operator, a.ID, "tried caching the tokens"); err != nil {
		t.Fatal(err)
	}
	ids := func(q string) []string {
		t.Helper()
		ts, err := s.Search(ctx, q, AllWords, 10)
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		var out []string
		for _, tk := range ts {
			out = append(out, tk.ID)
		}
		slices.Sort(out)
		return out
	}
	both := []string{a.ID, b.ID}
	slices.Sort(both)
	for q, want := range map[string][]string{
		"run":                   {a.ID}, // stemmed
		"parsers":               both,
		"mo-3f9k":               {a.ID},
		"cache":                 {a.ID}, // a note
		`say "hi"`:              nil,
		`parser AND OR NEAR( *`: nil,
		`"`:                     nil,
		"":                      nil,
		"col:parser":            nil,
		"login timeout":         {c.ID}, // title and description
		"timeout caching":       nil,
		"parser tokens":         {a.ID}, // title and a note
		"parser\x00tokens":      {a.ID},
		// Punctuation on its own has no words for FTS5 to match.
		"parser & tokens":     {a.ID},
		"login - timeout":     {c.ID},
		"login — \U0001F525":  {c.ID},
		"& -":                 nil,
		"login login timeout": {c.ID},
	} {
		if got := ids(q); !slices.Equal(got, want) {
			t.Errorf("%q: %v, want %v", q, got, want)
		}
	}
	if _, err := s.Edit(ctx, Operator, a.ID, ticket.Guard{}, Edit{Title: ptr("Lexer crash")}); err != nil {
		t.Fatal(err)
	}
	if got := ids("running"); got != nil {
		t.Error("old title still found:", got)
	}
	if got := ids("lexer"); !slices.Equal(got, []string{a.ID}) {
		t.Error("new title:", got)
	}
	if got := ids("cache"); !slices.Equal(got, []string{a.ID}) {
		t.Error("note lost on edit:", got)
	}

	hits, err := s.Search(ctx, "docs timeout nothing", AnyWord, 10)
	if err != nil || len(hits) != 2 {
		t.Fatal("any word:", hits, err)
	}
	// The ticket whose best row matches best comes first.
	top, err := s.Search(ctx, "parser parsers docs", AnyWord, 1)
	if err != nil || len(top) != 1 || top[0].ID != b.ID {
		t.Fatal("rank:", top, err)
	}
	// SQLite's limit on a compound SELECT; repeats don't count towards it.
	if got := ids(strings.Repeat("parser ", 600)); !slices.Equal(got, []string{b.ID}) {
		t.Error("repeated word:", got)
	}
	var many []string
	for i := range 600 {
		many = append(many, fmt.Sprint("word", i))
	}
	if _, err := s.Search(ctx, strings.Join(many, " "), AllWords, 10); err == nil || !strings.Contains(err.Error(), "at most 100") {
		t.Error("600 words:", err)
	}
	if _, err := s.Search(ctx, strings.Join(many, " "), AnyWord, 10); err != nil {
		t.Error("600 words, any:", err)
	}
	for _, limit := range []int{0, -1} {
		if _, err := s.Search(ctx, "parser", AllWords, limit); err == nil {
			t.Error("limit", limit)
		}
	}
}

func TestCloseFiled(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	mine := mustCreate(t, s, Operator, New{Title: "mine", Labels: approved})
	s.Claim(ctx, run1, mine.ID, rev(mine))
	n1 := mustCreate(t, s, run1, New{Title: "n1"})
	n2 := mustCreate(t, s, run1, New{Title: "n2"})
	n3 := mustCreate(t, s, run1, New{Title: "n3"})
	n3, _ = s.AddLabel(ctx, Operator, n3.ID, "approved", ticket.Guard{})
	s.Claim(ctx, run2, n3.ID, rev(n3))
	s.Defer(ctx, Operator, n2.ID, ticket.Guard{}, "")
	elsewhere := mustCreate(t, s, run2, New{Title: "elsewhere"})

	filed, err := s.FiledBy(ctx, "r1")
	if err != nil {
		t.Fatal(err)
	}
	closed, skipped, err := s.CloseFiled(ctx, Operator, filed, "not needed")
	want := []string{n1.ID, n2.ID}
	slices.Sort(want)
	if err != nil || !slices.Equal(closed, want) || skipped != nil {
		t.Fatal(closed, skipped, err, want)
	}
	for id, status := range map[string]string{n1.ID: StatusClosed, n2.ID: StatusClosed, n3.ID: StatusInProgress, mine.ID: StatusInProgress, elsewhere.ID: StatusOpen} {
		if got, _ := s.Get(ctx, id); got.Status != status {
			t.Errorf("%s: %s, want %s", id, got.Status, status)
		}
	}
	events, _ := s.Events(ctx, n1.ID)
	if last := events[len(events)-1]; last.Kind != "close" || string(last.Data) != `{"note":"not needed"}` {
		t.Fatal(last)
	}
}

// TestCloseFiledShownOnly closes only what was shown, as it was shown: a
// ticket filed, edited or claimed after the listing stays open.
func TestCloseFiledShownOnly(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	edited := mustCreate(t, s, run1, New{Title: "edited"})
	claimed := mustCreate(t, s, run1, New{Title: "claimed"})
	kept := mustCreate(t, s, run1, New{Title: "kept"})
	shown, _ := s.FiledBy(ctx, "r1")
	later := mustCreate(t, s, run1, New{Title: "later"})
	s.AddLabel(ctx, Operator, edited.ID, "approved", ticket.Guard{})
	claimed, _ = s.AddLabel(ctx, Operator, claimed.ID, "approved", ticket.Guard{})
	s.Claim(ctx, run2, claimed.ID, rev(claimed))
	closed, skipped, err := s.CloseFiled(ctx, Operator, shown, "")
	if err != nil || !slices.Equal(closed, []string{kept.ID}) || len(skipped) != 2 {
		t.Fatal(closed, skipped, err)
	}
	for _, sk := range skipped {
		if !errors.Is(sk.Err, ticket.ErrChanged) {
			t.Fatal(sk)
		}
	}
	for _, id := range []string{edited.ID, later.ID} {
		if got, _ := s.Get(ctx, id); got.Status != StatusOpen {
			t.Errorf("%s: %s", id, got.Status)
		}
	}
}

// TestFiledByEmptyRun: Actor{""} is the operator, so an unset run ID would
// otherwise list the operator's backlog for closing.
func TestFiledByEmptyRun(t *testing.T) {
	s := openTest(t)
	mustCreate(t, s, Operator, New{Title: "operator's"})
	if _, err := s.FiledBy(t.Context(), ""); err == nil {
		t.Fatal("FiledBy accepted an empty run")
	}
}

// TestCloseFiledSkips closes the rest when one filed ticket has an open
// child, wherever it sorts.
func TestCloseFiledSkips(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	for i := range 6 {
		mustCreate(t, s, run1, New{Title: fmt.Sprint("n", i)})
	}
	filed, _ := s.FiledBy(ctx, "r1")
	parent := filed[2].ID
	mustCreate(t, s, Operator, New{Title: "child", Links: []Link{{Parent, parent}}})
	closed, skipped, err := s.CloseFiled(ctx, Operator, filed, "")
	var oc *OpenChildrenError
	if err != nil || len(closed) != 5 || slices.Contains(closed, parent) ||
		len(skipped) != 1 || skipped[0].ID != parent || !errors.As(skipped[0].Err, &oc) {
		t.Fatal(closed, skipped, err)
	}
}

// TestConcurrentCreates has runs on separate handles file tickets at once.
// Create reads before it writes, so without _txlock=immediate a writer that
// committed in between fails it with SQLITE_BUSY instead of making it wait.
func TestConcurrentCreates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tickets.db")
	var wg sync.WaitGroup
	for i := range 4 {
		s, err := Open(path, options())
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		for j := range 8 {
			wg.Go(func() {
				if _, err := s.Create(t.Context(), Actor{Run: fmt.Sprintf("r%d-%d", i, j)}, New{Title: "found"}); err != nil {
					t.Error(err)
				}
			})
		}
	}
	wg.Wait()
}

// Close keeps the assignee, so a closed ticket still says who did the work;
// release, even the operator's, leaves it.
func TestReleaseKeepsClosedAssignee(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	a := mustCreate(t, s, Operator, New{Title: "a", Labels: approved})
	if _, err := s.Claim(ctx, run1, a.ID, rev(a)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CloseTicket(ctx, Operator, a.ID, ticket.Guard{}, false, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Release(ctx, Operator, a.ID, ticket.Guard{}); err == nil || !strings.Contains(err.Error(), "is closed, not in progress") {
		t.Fatal(err)
	}
	if got, err := s.Get(ctx, a.ID); err != nil || got.Status != StatusClosed || got.Assignee != "mola:r1" {
		t.Fatalf("%+v %v", got, err)
	}
}

// FiledBy runs once per finished run on every dashboard refresh, so it must
// not scan the backlog.
func TestFiledByUsesIndex(t *testing.T) {
	s := openTest(t)
	rows, err := s.db.Query(`EXPLAIN QUERY PLAN `+filedBy, run1.String())
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if got := strings.Join(plan, "\n"); !strings.Contains(got, "SEARCH t USING INDEX tickets_filed (created_by=?)") {
		t.Fatal(got)
	}
}

// Deleting search rows scans the whole search table, so writing a field that
// had no text must not: an import would take time quadratic in its tickets.
// The planted row, which nothing else could make, shows whether it did.
func TestSearchRowsNotDeletedForNewText(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	a := mustCreate(t, s, Operator, New{Title: "a"})
	if _, err := s.db.Exec(`INSERT INTO ticket_search(ticket_id, field, body) VALUES(?, 'acceptance', 'planted')`, a.ID); err != nil {
		t.Fatal(err)
	}
	count := func() (n int) {
		if err := s.db.QueryRow(`SELECT count(*) FROM ticket_search WHERE ticket_id = ? AND field = 'acceptance'`, a.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := s.Edit(ctx, Operator, a.ID, ticket.Guard{}, Edit{Acceptance: ptr("first")}); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 2 {
		t.Fatal("scanned for rows that can't exist:", n)
	}
	if _, err := s.Edit(ctx, Operator, a.ID, ticket.Guard{}, Edit{Acceptance: ptr("second")}); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 1 {
		t.Fatal("old text kept:", n)
	}
}

// Invalid UTF-8 reads back changed, so a label holding it could never be
// removed. Every text is refused, and nothing is stored.
func TestInvalidUTF8Refused(t *testing.T) {
	ctx := t.Context()
	s := openTest(t)
	a := mustCreate(t, s, Operator, New{Title: "a"})
	const bad = "\xe9t\xe9"
	before := snapshot(t, s)
	for name, err := range map[string]error{
		"title":     second(s.Create(ctx, Operator, New{Title: bad})),
		"new label": second(s.Create(ctx, Operator, New{Title: "ok", Labels: []string{bad}})),
		"label":     second(s.AddLabel(ctx, Operator, a.ID, bad, ticket.Guard{})),
		"note":      second(s.Note(ctx, Operator, a.ID, bad)),
		"edit":      second(s.Edit(ctx, Operator, a.ID, ticket.Guard{}, Edit{Description: ptr(bad)})),
	} {
		if err == nil || !strings.Contains(err.Error(), "isn't valid UTF-8") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if after := snapshot(t, s); after != before {
		t.Fatal("stored:\n", after)
	}
}
