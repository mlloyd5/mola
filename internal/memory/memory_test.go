package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticketdb"
	"modernc.org/sqlite"
)

// project is a populated pair of databases: a run of ticket bug that passed, a
// holdout run, and a ticket nobody ran.
type project struct {
	Options
	bug, idea string
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func populated(t *testing.T) project {
	t.Helper()
	ctx := t.Context()
	// A path SQLite would misread unless it is escaped.
	dir := filepath.Join(t.TempDir(), "a b%20#?")
	p := project{Options: Options{Runs: filepath.Join(dir, "mola.db"), Tickets: filepath.Join(dir, "tickets.db"), Limits: DefaultLimits}}
	ts, err := ticketdb.Open(p.Tickets, ticketdb.Options{})
	check(t, err)
	t.Cleanup(func() { ts.Close() })
	bug, err := ts.Create(ctx, ticketdb.Operator, ticketdb.New{Title: "Parser crashes", Description: "on empty input", Labels: []string{"approved"}})
	check(t, err)
	idea, err := ts.Create(ctx, ticketdb.Operator, ticketdb.New{Title: "Rewrite the lexer"})
	check(t, err)
	p.bug, p.idea = bug.ID, idea.ID
	run := ticketdb.Actor{Run: "r1"}
	_, err = ts.Claim(ctx, run, bug.ID, fmt.Sprint(bug.Revision))
	check(t, err)
	_, err = ts.Note(ctx, run, bug.ID, "Guarded the tokenizer; fixtures live in testdata")
	check(t, err)

	st, err := store.Open(p.Runs)
	check(t, err)
	t.Cleanup(func() { st.Close() })
	for _, r := range []struct {
		id      string
		holdout bool
		output  string
	}{{"r1", false, "fixed the parser\nwith a guard"}, {"r2", true, "hiddenholdoutanswer"}} {
		at := time.Now()
		check(t, st.CreateRun(ctx, &store.Run{ID: r.id, Flow: "fix", Event: `{"n":1}`, Status: store.StatusRunning, StartedAt: at, Profile: store.Profile{Holdout: r.holdout}}))
		call := store.Invocation{RunID: r.id, Seq: 1, Branch: -1, Step: "work", Agent: "a", Harness: "echo", PromptHash: "h" + r.id, Prompt: "please repair " + r.id}
		check(t, st.StartInvocation(ctx, call))
		call.Outcome = "ok"
		check(t, st.EndInvocation(ctx, call))
		_, err := st.AddReports(ctx, r.id, 1, "work", []store.Report{{Branch: -1, Agent: "a", Findings: []store.Finding{{Severity: "high", Title: "loses " + strings.Fields(r.output)[0], File: "lex.go", Body: "overflows " + r.id}}}})
		check(t, err)
		check(t, st.StartStep(ctx, r.id, 1, "work", "prompt", 1, at))
		_, err = st.Post(ctx, store.Author{RunID: r.id, Seq: 1, Branch: -1, Step: "work", Agent: "a"}, store.Message{Topic: "t", Kind: "note", Body: "hello from " + r.id})
		check(t, err)
		check(t, st.AddStep(ctx, &store.StepRecord{RunID: r.id, Seq: 1, Step: "work", Kind: "prompt", Status: "ok", Output: r.output, StartedAt: at, FinishedAt: at}))
	}
	return p
}

func open(t *testing.T, o Options) *Memory {
	t.Helper()
	m, err := Open(t.Context(), o)
	check(t, err)
	t.Cleanup(func() { m.Close() })
	return m
}

// one is the only value a query returns.
func one(t *testing.T, m *Memory, q string) any {
	t.Helper()
	res, err := m.Query(t.Context(), q)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	if len(res.Rows) != 1 || len(res.Rows[0]) != 1 {
		t.Fatalf("%s: %v", q, res.Rows)
	}
	return res.Rows[0][0]
}

func TestQueryReadsTheViews(t *testing.T) {
	p := populated(t)
	m := open(t, p.Options)
	for q, want := range map[string]any{
		"SELECT ticket_id FROM runs WHERE run_id='r1'":                                                  p.bug, // claimed, not in the event
		"SELECT count(*) FROM runs":                                                                     int64(2),
		"SELECT count(*) FROM RUNS r JOIN steps USING(run_id) JOIN calls USING(run_id,seq)":             int64(2),
		"SELECT title||flow||status||branch||coalesce(exit,'none') FROM findings WHERE run_id='r1'":     "loses fixedfixcandidate-1none",
		"SELECT holdout FROM runs WHERE run_id='r2'":                                                    int64(1),
		"SELECT output FROM calls WHERE run_id='r1'":                                                    "fixed the parser\nwith a guard",
		"SELECT p.text FROM calls JOIN prompts p USING(prompt_sha256) WHERE calls.run_id='r1'":          "please repair r1",
		"SELECT writer FROM tickets WHERE ticket_id='" + p.bug + "'":                                    "operator", // though a run claimed and noted it
		"SELECT body||flow||writer FROM messages WHERE run_id='r1'":                                     "hello from r1fixrun",
		"SELECT writer||run_id FROM notes":                                                              "runr1",
		"SELECT group_concat(kind) FROM events WHERE ticket_id='" + p.bug + "'":                         "create,claim,note",
		"SELECT value FROM tickets, json_each(labels)":                                                  "approved",
		"SELECT count(*) FROM (SELECT 1 UNION SELECT 2)":                                                int64(2),
		"WITH x AS (SELECT run_id FROM runs) SELECT count(*) FROM x":                                    int64(2),
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<9) SELECT max(i) FROM n;": int64(9),
		"SELECT run_id FROM run_search WHERE run_search MATCH 'parsers AND guard'":                      "r1", // stemmed
		"SELECT snippet(run_search,-1,'[',']','…',3) FROM run_search WHERE run_search MATCH 'repair'":   "please [repair] r1",
		"SELECT count(*) FROM run_search":                                                               int64(3),
		"SELECT field FROM ticket_search WHERE ticket_search MATCH 'tokenizer' ORDER BY rank":           "note",
		"SELECT flow FROM runs r JOIN run_search s USING(run_id) WHERE s.run_search MATCH 'guard'":      "fix",
	} {
		if got := one(t, m, q); got != want {
			t.Errorf("%s\n got %v\nwant %v", q, got, want)
		}
	}
}

// A run must not see holdout runs, however it asks.
func TestHoldoutRunsAreHiddenFromRuns(t *testing.T) {
	p := populated(t)
	p.InRun = true
	m := open(t, p.Options)
	for _, v := range []string{"runs", "steps", "calls", "findings", "prompts", "messages"} {
		if n := one(t, m, "SELECT count(*) FROM "+v); n != int64(1) {
			t.Errorf("%s has %v rows", v, n)
		}
	}
	for _, inRun := range []bool{true, false} {
		p.InRun = inRun
		if n := one(t, open(t, p.Options), "SELECT count(*) FROM run_search WHERE run_search MATCH 'hiddenholdoutanswer OR r2'"); n != int64(0) {
			t.Error("a holdout run is in the search index", n)
		}
	}
}

// Several notes in one second are common in a script, and a Beads import gives
// notes without a time the ticket's.
func TestNotesOfTheSameSecond(t *testing.T) {
	p := populated(t)
	ts, err := ticketdb.Open(p.Tickets, ticketdb.Options{})
	check(t, err)
	defer ts.Close()
	for _, text := range []string{"zebra one", "zebra two", "zebra two"} {
		_, err := ts.Note(t.Context(), ticketdb.Operator, p.idea, text)
		check(t, err)
	}
	groups, err := open(t, p.Options).Search(t.Context(), Search{Words: "zebra", Kinds: []string{"note"}, Limit: 5})
	check(t, err)
	var got []string
	for _, h := range groups[0].Hits {
		got = append(got, h.Text)
	}
	slices.Sort(got)
	if groups[0].Total != 3 || !slices.Equal(got, []string{"zebra one", "zebra two", "zebra two"}) {
		t.Error(groups[0].Total, got)
	}
}

func TestSearchForManyWords(t *testing.T) {
	m := open(t, populated(t).Options)
	var many strings.Builder
	for i := range 5000 {
		fmt.Fprintf(&many, "word%d ", i)
	}
	long := Search{Words: "parser " + many.String() + "tokenizer", Any: true, Limit: 5}
	groups, err := m.Search(t.Context(), long)
	if err != nil || groups[0].Total != 1 || groups[3].Total != 1 || groups[4].Total != 0 || groups[5].Total != 0 {
		t.Error("want what the first words find:", groups, err)
	}
	if n := long.Unused(); n != 5002-maxAny {
		t.Error("unused words:", n)
	}
	if _, err := m.Search(t.Context(), Search{Words: many.String(), Limit: 5}); err == nil || !strings.Contains(err.Error(), "-any") {
		t.Error("want a way to search for all of them:", err)
	}
	if _, err := m.Search(t.Context(), Search{Words: many.String(), Kinds: []string{"error"}, Limit: 5}); err != nil {
		t.Error("only a search of tickets needs the limit:", err)
	}
}

func TestQueryRefusesEverythingElse(t *testing.T) {
	p := populated(t)
	before, err := os.ReadFile(p.Runs)
	check(t, err)
	p.InRun = true
	m := open(t, p.Options)
	outside := filepath.Join(t.TempDir(), "out.db")
	const refused, syntax, one = "query refused", "must start with SELECT or WITH", "one statement"
	for q, want := range map[string]string{
		// Not a query.
		"":                              syntax,
		"PRAGMA table_info(runs)":       syntax,
		"ATTACH '" + outside + "' AS x": syntax,
		"VACUUM INTO '" + outside + "'": syntax,
		"EXPLAIN SELECT 1":              syntax,
		"DELETE FROM runs":              syntax,
		"-- SELECT\nDELETE FROM runs":   syntax,
		"selection":                     syntax,
		"SELECT 1; DELETE FROM runs":    one,
		"SELECT 1; SELECT 2":            one,
		"SELECT ';'":                    one,
		// Writes that start with WITH.
		"WITH x AS (SELECT 1) DELETE FROM run_search":                               refused,
		"WITH x AS (SELECT 1) INSERT INTO run_search(body) VALUES('x')":             refused,
		"WITH x AS (SELECT 1) INSERT INTO run_search(run_search) VALUES('rebuild')": refused,
		"WITH x AS (SELECT 1) UPDATE run_search_config SET v=1":                     refused,
		// Stored tables, directly and with their columns unused.
		"SELECT * FROM run_profiles":                                          refused,
		"SELECT * FROM Run_Profiles":                                          refused,
		"SELECT count(*) FROM run_profiles":                                   refused,
		"SELECT EXISTS(SELECT 1 FROM RUN_PROFILES)":                           refused,
		"SELECT 1 FROM runs, run_profiles":                                    refused,
		"SELECT (SELECT max(value) FROM cursors)":                             refused,
		"SELECT flow FROM runs UNION SELECT token FROM inbox":                 refused,
		"SELECT * FROM main.runs":                                             "no such table",
		"SELECT * FROM invocations WHERE run_id IN (SELECT run_id FROM runs)": refused,
		// A WITH clause or an alias isn't one of the views, whatever its name.
		"WITH runs AS (SELECT * FROM run_profiles) SELECT * FROM runs":              refused,
		"WITH steps AS (SELECT * FROM invocations) SELECT * FROM steps":             refused,
		"SELECT * FROM (SELECT * FROM run_profiles) AS runs":                        refused,
		"SELECT * FROM (SELECT count(*) FROM run_profiles) AS runs":                 refused,
		"WITH runs AS MATERIALIZED (SELECT * FROM run_profiles) SELECT * FROM runs": refused,
		// The schema, which has the hidden names in it.
		"SELECT sql FROM sqlite_schema":           refused,
		"SELECT sql FROM sqlite_temp_schema":      refused,
		"SELECT sql FROM temp.sqlite_master":      refused,
		"SELECT count(*) FROM sqlite_temp_master": refused,
		"SELECT * FROM pragma_database_list":      refused,
		"SELECT * FROM pragma_table_info('runs')": refused,
		"SELECT * FROM pragma_journal_mode":       refused,
		"SELECT load_extension('x')":              refused,
		"SELECT length(zeroblob(1000000000))":     "over 16 MB",
		"SELECT nope FROM runs":                   "mola memory describe",
	} {
		res, err := m.Query(t.Context(), q)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s\n want an error with %q, got %v %v", q, want, res.Rows, err)
		} else if strings.Contains(err.Error(), m.guard.runs) || strings.Contains(err.Error(), m.guard.prefix) {
			t.Errorf("%s: the error shows a hidden name: %v", q, err)
		}
	}
	if _, err := os.Stat(outside); !errors.Is(err, os.ErrNotExist) {
		t.Error("a query wrote a file")
	}
	if after, err := os.ReadFile(p.Runs); err != nil || string(after) != string(before) {
		t.Error("a query changed mola.db", err)
	}
}

// Should the authorizer let a write through, the connection still refuses it.
func TestConnectionIsReadOnly(t *testing.T) {
	m := open(t, populated(t).Options)
	unguard := func(c any) error { return c.(sqlite.AuthorizerRegisterer).RegisterAuthorizer(nil) }
	check(t, m.conn.Raw(unguard))
	for _, pragma := range []string{"PRAGMA query_only=ON", "PRAGMA query_only=OFF"} {
		check(t, m.exec(t.Context(), pragma))
		if err := m.exec(t.Context(), "DELETE FROM "+m.guard.runs+".runs"); err == nil || !strings.Contains(err.Error(), "readonly") {
			t.Errorf("after %s: %v", pragma, err)
		}
	}
}

func TestQueryLimits(t *testing.T) {
	p := populated(t)
	p.Limits = Limits{Rows: 3, Bytes: 100, Time: time.Minute}
	m := open(t, p.Options)
	const count = "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n%s) "
	res, err := m.Query(t.Context(), fmt.Sprintf(count, " WHERE i<4")+"SELECT i FROM n")
	if err != nil || len(res.Rows) != 3 || !strings.Contains(res.Stopped, "3 rows") {
		t.Fatal(res, err)
	}
	if res, err = m.Query(t.Context(), fmt.Sprintf(count, " WHERE i<3")+"SELECT i FROM n"); err != nil || len(res.Rows) != 3 || res.Stopped != "" {
		t.Fatal("exactly the limit isn't over it:", res, err)
	}
	res, err = m.Query(t.Context(), "SELECT 'first', printf('%.99c','é') UNION ALL SELECT 'second','x'")
	if err != nil || len(res.Rows) != 1 || !strings.Contains(res.Stopped, "inside the last row") {
		t.Fatal(res, err)
	}
	if got := res.Rows[0][1].(string); got != strings.Repeat("é", 47) {
		t.Fatalf("cut inside a character or in the wrong place: %d %q", len(got), got)
	}
	m.limits.Time = 200 * time.Millisecond
	res, err = m.Query(t.Context(), fmt.Sprintf(count, "")+"SELECT count(*) FROM n")
	if !errors.Is(err, ErrTime) || res.Stopped == "" {
		t.Fatal(res, err)
	}
	m.limits.Time = time.Minute
	// The next query still works, and is still guarded.
	if n := one(t, m, "SELECT count(*) FROM runs"); n != int64(2) {
		t.Fatal(n)
	}
	if _, err := m.Query(t.Context(), "SELECT * FROM cursors"); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatal(err)
	}
	if _, err := m.Query(t.Context(), "SELECT 1"+strings.Repeat(",1", maxColumns)); err == nil || !strings.Contains(err.Error(), "too many columns") {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := m.Query(ctx, "SELECT 1"); errors.Is(err, ErrTime) || err == nil {
		t.Fatal("cancelling isn't running out of time:", err)
	}
}

// SQLite can't stop inside one call of a function, and this one takes minutes.
func TestQueryThatDoesNotStop(t *testing.T) {
	const slow = "SELECT instr(printf('%.9000000c','a'),printf('%.4000000c','a')||'b')"
	p := populated(t)
	p.Limits.Time = 100 * time.Millisecond
	m := open(t, p.Options)
	if res, err := m.Query(t.Context(), slow); !errors.Is(err, ErrTime) || res.Stopped == "" || !m.stuck {
		t.Error(res, err, m.stuck)
	}
	check(t, m.Close()) // must not wait either

	p.Limits.Time = time.Hour
	m = open(t, p.Options)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := m.Query(ctx, slow); err == nil || errors.Is(err, ErrTime) || !m.stuck {
		t.Error("cancelling must end it as well:", err)
	}
}

// Go doesn't see what SQLite allocates, so this measures a process of its own.
func TestSortingLargeOutputsTakesLittleMemory(t *testing.T) {
	const child = "MOLA_TEST_SORT"
	if path := os.Getenv(child); path != "" {
		m := open(t, Options{Runs: path, Limits: Limits{Rows: 5, Bytes: 1 << 20, Time: time.Minute}})
		res, err := m.Query(t.Context(), "SELECT a.output,b.output FROM steps a,steps b ORDER BY a.started_at,b.seq")
		if err != nil || len(res.Rows) != 5 {
			t.Fatal(len(res.Rows), err)
		}
		return
	}
	path := filepath.Join(t.TempDir(), "mola.db")
	st, err := store.Open(path)
	check(t, err)
	defer st.Close()
	at := time.Now()
	check(t, st.CreateRun(t.Context(), &store.Run{ID: "r", Flow: "f", Status: store.StatusRunning, StartedAt: at}))
	for i := range 45 {
		check(t, st.AddStep(t.Context(), &store.StepRecord{RunID: "r", Seq: i + 1, Step: "s", Output: strings.Repeat("0123456789abcde\n", 4<<10), StartedAt: at, FinishedAt: at}))
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), child+"="+path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	used := cmd.ProcessState.SysUsage().(*syscall.Rusage).Maxrss
	if runtime.GOOS != "darwin" {
		used <<= 10 // others count in KB
	}
	// The sorted rows are 250 MB.
	if used > 200<<20 {
		t.Errorf("the query took %d MB", used>>20)
	}
}

// A project may have run flows and have no tickets, or the reverse.
func TestMissingDatabases(t *testing.T) {
	p := populated(t)
	for name, o := range map[string]Options{
		"none":       {},
		"no tickets": {Runs: p.Runs},
		"no runs":    {Tickets: p.Tickets},
	} {
		o.Limits = DefaultLimits
		m := open(t, o)
		tables, err := m.Describe(t.Context())
		check(t, err)
		for _, x := range tables {
			inTickets := slices.Contains([]string{"tickets", "notes", "events", "ticket_search"}, x.Name)
			if want := inTickets && o.Tickets != "" || !inTickets && o.Runs != ""; (x.Rows > 0) != want {
				t.Errorf("%s: %s has %d rows", name, x.Name, x.Rows)
			}
		}
		if _, err := m.Search(t.Context(), Search{Words: "parser", Limit: 5}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestDescribeMatchesTheTables(t *testing.T) {
	p := populated(t)
	st, err := store.Open(p.Runs)
	check(t, err)
	defer st.Close()
	check(t, st.AddStep(t.Context(), &store.StepRecord{RunID: "r1", Seq: 2, Step: "check", Kind: "shell", Status: "error", Error: "exit 1", Output: "the parser hit a timeout"}))
	m := open(t, p.Options)
	tables, err := m.Describe(t.Context())
	check(t, err)
	if len(tables) != 11 {
		t.Fatal(tables)
	}
	for _, x := range tables {
		res, err := m.Query(t.Context(), "SELECT * FROM "+x.Name)
		if err != nil || !slices.Equal(res.Columns, x.Columns) || len(res.Rows) != x.Rows || x.Rows == 0 {
			t.Errorf("%s: %v rows, columns %v, described as %+v %v", x.Name, len(res.Rows), res.Columns, x, err)
		}
	}
	// Each example finds something, once its IDs are those of a real run.
	real := strings.NewReplacer("20260101-000000-ab12cd", "r1", "t-8k2p", p.bug, "seq=3", "seq=1")
	for _, e := range Examples {
		if res, err := m.Query(t.Context(), real.Replace(e.SQL)); err != nil || len(res.Rows) == 0 {
			t.Errorf("example %q: %+v %v", e.About, res, err)
		}
	}
}

func TestSearch(t *testing.T) {
	p := populated(t)
	m := open(t, p.Options)
	found := func(s Search) string {
		t.Helper()
		s.Limit = 5
		groups, err := m.Search(t.Context(), s)
		check(t, err)
		var out []string
		for _, g := range groups {
			if len(g.Hits) != g.Total {
				t.Errorf("%+v: %d hits of %d", s, len(g.Hits), g.Total)
			}
			for _, h := range g.Hits {
				if h.At == "" || h.Text == "" || h.Score <= 0 {
					t.Errorf("incomplete hit %+v", h)
				}
				out = append(out, g.Kind+":"+strings.TrimPrefix(h.RunID+"/"+h.Ticket, "/")+":"+h.Writer)
			}
		}
		return strings.Join(out, " ")
	}
	output, prompt := "output:r1/"+p.bug+":run", "prompt:r1/"+p.bug+":mixed"
	bug, idea, note := "ticket:"+p.bug+":operator", "ticket:"+p.idea+":operator", "note:r1/"+p.bug+":run"
	for _, c := range []struct {
		s    Search
		want string
	}{
		{Search{Words: "parser"}, output + " " + bug},
		{Search{Words: "guarding"}, output + " " + note}, // stemmed
		{Search{Words: "repair"}, prompt},
		{Search{Words: "crashes empty"}, bug}, // one in the title, one in the description
		{Search{Words: "crashes lexer"}, ""},
		{Search{Words: "crashes lexer", Any: true}, bug + " " + idea},
		{Search{Words: "parser", Kinds: []string{"ticket"}}, bug},
		{Search{Words: "parser", Writer: "operator"}, bug},
		{Search{Words: "parser", Writer: "run"}, output},
		{Search{Words: "parser lexer", Any: true, Flow: "fix"}, output + " " + bug},
		{Search{Words: "parser lexer tokenizer", Any: true, Ticket: p.bug}, output + " " + bug + " " + note},
		{Search{Words: "parser tokenizer repair", Any: true, Not: "r1"}, bug},
		{Search{Words: "parser", Since: time.Now().Add(time.Hour)}, ""},
		{Search{Words: "parser", Since: time.Now().Add(-time.Hour)}, output + " " + bug},
		{Search{Words: `guard" OR body:x (`}, ""}, // text, not FTS5 syntax
		{Search{Words: "hiddenholdoutanswer"}, ""},
		{Search{Words: "overflow"}, "finding:r1/" + p.bug + ":run"},
		{Search{Words: "overflow", Writer: "mixed"}, ""},
		{Search{Words: "fixed", Kinds: []string{"finding"}, Flow: "fix"}, "finding:r1/" + p.bug + ":run"},
	} {
		if got := found(c.s); got != c.want {
			t.Errorf("%+v\n got %s\nwant %s", c.s, got, c.want)
		}
	}
	if _, err := m.Search(t.Context(), Search{Words: " - "}); err == nil {
		t.Error("searched for nothing")
	}
	groups, err := m.Search(t.Context(), Search{Words: "parser lexer", Any: true, Kinds: []string{"ticket"}, Limit: 1})
	if err != nil || len(groups) != 1 || groups[0].Total != 2 || len(groups[0].Hits) != 1 {
		t.Error("the total must count what the limit leaves out:", groups, err)
	}
}
