package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/secret"
)

// indexed lists the rows of run_search that hold words, as kind run/seq/branch.
func indexed(t *testing.T, s *Store, words string) string {
	t.Helper()
	rows, err := s.db.Query("SELECT kind||' '||run_id||'/'||seq||'/'||branch FROM run_search WHERE run_search MATCH ? ORDER BY 1", words)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, ", ")
}

func exec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// history records one of everything that is searched, in run id.
func history(t *testing.T, s *Store, id string, holdout bool) {
	t.Helper()
	ctx, at := t.Context(), time.Now()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(s.CreateRun(ctx, &Run{ID: id, Flow: "f", Status: StatusRunning, StartedAt: at, Profile: Profile{Holdout: holdout}}))
	call := func(seq, branch int, prompt, outcome, detail string) {
		t.Helper()
		c := Invocation{RunID: id, Seq: seq, Branch: branch, Step: "s", Agent: "a", PromptHash: prompt, Prompt: prompt}
		check(s.StartInvocation(ctx, c))
		c.Outcome, c.Detail = outcome, detail
		check(s.EndInvocation(ctx, c))
	}
	step := func(seq int, output, judgment, errText string, cs ...Candidate) {
		t.Helper()
		check(s.AddStep(ctx, &StepRecord{RunID: id, Seq: seq, Step: "s", Output: output, Judgment: judgment, Error: errText, StartedAt: at, FinishedAt: at}, cs...))
	}
	call(1, -1, "promptword", "ok", "")
	step(1, "outputword", "", "")
	// The step's own output repeats its branches, in JSON.
	call(2, 0, "sharedword", "ok", "")
	call(2, 1, "sharedword", "error", "detailword of the call")
	call(2, -2, "judgeprompt", "ok", "")
	step(2, `["firstbranch","secondbranch"]`, "judgeword", "", Candidate{Index: 0, Output: "firstbranch"}, Candidate{Index: 1, Output: "secondbranch", Error: "a: detailword of the call"})
	call(3, -1, "promptword", "error", "lastdetail")
	step(3, "", "", "step s: lastdetail")
	step(4, "", "", "shellerror without a call")
	step(5, `{"notice":"`+MemoryNotice+` ...","rows":["recalledword"]}`, "", "")
	call(6, -1, "askedword first. "+MemoryNotice+" recalledword", "ok", "")
	step(6, "", "", "")
	// The step and the branches say more than the call.
	call(7, -1, "promptword", "limit_turns", "turnsdetail")
	step(7, "", "", "step s: claude reached its ceiling: turnsdetail")
	call(8, 0, "promptword", "error", "zerodetail")
	call(8, 1, "promptword", "error", "onedetail")
	step(8, "", "", "step s: all 2 parallel attempts failed: a: zerodetail", Candidate{Index: 0, Error: "a: zerodetail"}, Candidate{Index: 1, Error: "a: onedetail"})
	call(9, -1, "promptword", "error", "unquoteddetail")
	step(9, "", "", "step s: something else")
}

var historyWords = map[string]string{
	"outputword": "output %[1]s/1/-1", "promptword": "prompt %[1]s/1/-1", "sharedword": "prompt %[1]s/2/0", "judgeprompt": "prompt %[1]s/2/-2",
	"firstbranch": "output %[1]s/2/0", "secondbranch": "output %[1]s/2/1", "judgeword": "output %[1]s/2/-2",
	"detailword": "error %[1]s/2/1", "lastdetail": "error %[1]s/3/-1", "shellerror": "error %[1]s/4/-1", "recalledword": "", "askedword": "prompt %[1]s/6/-1",
	"ceiling": "error %[1]s/7/-1", "turnsdetail": "error %[1]s/7/-1",
	"parallel": "error %[1]s/8/-1", "zerodetail": "error %[1]s/8/-1", "onedetail": "error %[1]s/8/1",
	"unquoteddetail": "error %[1]s/9/-1",
}

func TestSearchIndexIsWrittenWithTheText(t *testing.T) {
	s, _ := openT(t)
	history(t, s, "r", false)
	for word, want := range historyWords {
		if want != "" {
			want = fmt.Sprintf(want, "r")
		}
		if got := indexed(t, s, word); got != want {
			t.Errorf("%s: got %q, want %q", word, got, want)
		}
	}
	if n, err := s.SearchBacklog(t.Context()); err != nil || n != 0 {
		t.Error("a new run was left for later", n, err)
	}
}

func TestHoldoutRunsAreNeverIndexed(t *testing.T) {
	s, _ := openT(t)
	history(t, s, "hold", true)
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM run_search").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	// An ordinary run with the same prompt makes it searchable, as its own.
	history(t, s, "r", false)
	if got := indexed(t, s, "promptword"); got != "prompt r/1/-1" {
		t.Error(got)
	}
	history(t, s, "again", false)
	if got := indexed(t, s, "promptword"); got != "prompt r/1/-1" {
		t.Error("the same prompt was indexed twice:", got)
	}
}

func TestSearchIndexHoldsNoSecrets(t *testing.T) {
	ctx := t.Context()
	s, path := openT(t)
	started(t, s, "r")
	call := Invocation{RunID: "r", Seq: 1, Branch: -1, PromptHash: "h", Prompt: "use zyxcanaryone1 and zyxcanarytwo2"}
	s.Secrets = secret.New([]string{"A_PASSWORD=zyxcanaryone1"}, nil)
	if err := s.StartInvocation(ctx, call); err != nil {
		t.Fatal(err)
	}
	if one, two := indexed(t, s, "zyxcanaryone1"), indexed(t, s, "zyxcanarytwo2"); one != "" || two == "" {
		t.Fatal(one, two)
	}
	// Another run knows the second one.
	s.Secrets = secret.New([]string{"B_PASSWORD=zyxcanarytwo2"}, nil)
	call.Seq = 2
	if err := s.StartInvocation(ctx, call); err != nil {
		t.Fatal(err)
	}
	if got := indexed(t, s, "zyxcanarytwo2"); got != "" {
		t.Fatal("still found:", got)
	}
	if got := indexed(t, s, "PASSWORD"); got != "prompt r/1/-1" {
		t.Fatal(got)
	}
	var kept int
	if err := s.db.QueryRow("SELECT count(*) FROM run_search_data WHERE instr(block,CAST('canarytwo' AS BLOB))").Scan(&kept); err != nil || kept != 0 {
		t.Errorf("%s still has the word in its index (%v)", path, err)
	}
}

func TestIndexedTextIsCapped(t *testing.T) {
	s, _ := openT(t)
	started(t, s, "r")
	at := time.Now()
	if err := s.AddStep(t.Context(), &StepRecord{RunID: "r", Seq: 1, Output: "head " + strings.Repeat("é", 65536) + " tail", StartedAt: at, FinishedAt: at}); err != nil {
		t.Fatal(err)
	}
	if indexed(t, s, "head") == "" || indexed(t, s, "tail") != "" {
		t.Error("want the start of a long output indexed, and not its end")
	}
}

// Purged words must not stay in FTS5's own tables, where a plain delete leaves
// them until some later write merges them away.
func TestPurgeClearsTheSearchIndex(t *testing.T) {
	ctx := t.Context()
	for _, all := range []bool{true, false} {
		s, path := openT(t)
		started(t, s, "r")
		// The first letters differ, as FTS5 leaves out what a word shares with
		// the one before it.
		word := func(i int) string { return fmt.Sprintf("%c%cxqzword%dend", 'a'+i%26, 'a'+i/26, i) }
		const prompts = 300
		for i := range prompts {
			text := strings.Repeat(word(i)+" common words ", 1+i%40)
			if err := s.StartInvocation(ctx, Invocation{RunID: "r", Seq: i + 1, PromptHash: word(i), Prompt: text}); err != nil {
				t.Fatal(err)
			}
		}
		exec(t, s.db, "UPDATE invocations SET started_at=CASE seq%2 WHEN 1 THEN '2026-11-01T00:00:00Z' ELSE '2026-12-02T00:00:00Z' END")
		// An older Mola purges without knowing about the index.
		exec(t, s.db, "DELETE FROM prompts WHERE hash=?", word(1))
		var before time.Time
		if !all {
			before = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		}
		if _, err := s.PurgePrompts(ctx, before); err != nil {
			t.Fatal(err)
		}
		var onDisk string
		for _, file := range []string{path, path + "-wal"} {
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			onDisk += string(b)
		}
		// The call's hash is the word itself, so look for it as FTS5 has it.
		exec(t, s.db, "UPDATE invocations SET prompt_sha256=seq")
		for i := range prompts {
			purged := all || i%2 == 0 || i == 1
			if found := indexed(t, s, word(i)) != ""; found == purged {
				t.Errorf("all=%t: word %d purged=%t but found=%t", all, i, purged, found)
			}
		}
		left := 0
		for i := range prompts {
			if (all || i%2 == 0) && strings.Contains(strings.ReplaceAll(onDisk, word(i), ""), word(i)[2:]) {
				left++
			}
		}
		if left > 0 {
			t.Errorf("all=%t: %d purged words are still on disk", all, left)
		}
		// The index must still take new rows and deletes.
		if err := s.StartInvocation(ctx, Invocation{RunID: "r", Seq: prompts + 1, PromptHash: "new", Prompt: "afterwards"}); err != nil {
			t.Fatal(err)
		}
		if indexed(t, s, "afterwards") == "" {
			t.Error("nothing is indexed after a purge")
		}
		exec(t, s.db, "INSERT INTO run_search(run_search,rank) VALUES('integrity-check',1)")
	}
}

// beforeIndex undoes the index, as in a database from before it existed.
func beforeIndex(t *testing.T, s *Store) {
	t.Helper()
	for _, q := range []string{"DELETE FROM run_search", "UPDATE prompts SET search_id=0", "INSERT OR IGNORE INTO search_backlog SELECT id FROM runs"} {
		exec(t, s.db, q)
	}
}

func TestOldRunsAreIndexedLater(t *testing.T) {
	ctx := t.Context()
	s, _ := openT(t)
	for _, id := range []string{"a", "live", "z"} {
		history(t, s, id, false)
	}
	history(t, s, "hold", true)
	exec(t, s.db, "UPDATE runs SET status='succeeded' WHERE id!='live'")
	// All but prompts, which belong to whichever run is indexed first.
	rows := func() (out string) {
		t.Helper()
		err := s.db.QueryRow("SELECT group_concat(row,char(10)) FROM (SELECT kind||run_id||seq||branch||step||at||body row FROM run_search WHERE kind!='prompt' ORDER BY 1)").Scan(&out)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	written := rows()
	beforeIndex(t, s)
	if n, err := s.SearchBacklog(ctx); err != nil || n != 3 {
		t.Fatal("want every finished run:", n, err)
	}
	for range 2 { // the second time finds nothing to do
		if err := s.IndexBacklog(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := indexed(t, s, "outputword"); got != "output a/1/-1, output z/1/-1" {
		t.Error("only finished runs are ready:", got)
	}
	if got := indexed(t, s, "promptword"); got != "prompt z/1/-1" {
		t.Error("want the newest run first, and one row for a prompt:", got)
	}
	exec(t, s.db, "UPDATE runs SET status='failed' WHERE id='live'")
	if err := s.IndexBacklog(ctx); err != nil {
		t.Fatal(err)
	}
	if got := rows(); got != written {
		t.Errorf("the backlog and the write path index different rows:\n%s\n\n%s", got, written)
	}
}

// A killed Mola leaves its run with the status running for good.
func TestKilledRunsAreIndexed(t *testing.T) {
	s, _ := openT(t)
	for _, id := range []string{"dead", "deadinstep", "asleep", "new"} {
		history(t, s, id, false)
		if id != "dead" {
			if err := s.StartStep(t.Context(), id, 10, "s", "shell", 1, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
	}
	beforeIndex(t, s)
	exec(t, s.db, "UPDATE runs SET started_at='2026-01-02T03:04:05.678Z' WHERE id!='new'")
	exec(t, s.db, "UPDATE run_activity SET heartbeat=unixepoch()-90000 WHERE run_id='deadinstep'")
	exec(t, s.db, "UPDATE run_activity SET heartbeat=unixepoch()-80000 WHERE run_id='asleep'")
	if err := s.IndexBacklog(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := indexed(t, s, "outputword"); got != "output dead/1/-1, output deadinstep/1/-1" {
		t.Error("want the runs without a heartbeat for a day:", got)
	}
}

func TestBacklogStopsAndGoesOn(t *testing.T) {
	s, _ := openT(t)
	at := time.Now()
	const runs = batchRows + 20
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := range runs {
		id := fmt.Sprintf("r%04d", i)
		for _, q := range []string{
			"INSERT INTO runs(id,flow,event_id,event,status,started_at) VALUES(?1,'f','e','{}','succeeded',?2)",
			"INSERT INTO steps(run_id,seq,step,kind,status,next,output,cost_usd,error,started_at,finished_at) VALUES(?1,1,'s','shell','ok','','backlogword',0,'',?2,?2)",
		} {
			if _, err := tx.Exec(q, id, at.UTC().Format(ts)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// Only the trigger can have queued these, as for a run an older Mola adds.
	if n, err := s.SearchBacklog(t.Context()); err != nil || n != runs {
		t.Fatal(n, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), batchPause/2)
	defer cancel()
	if err := s.IndexBacklog(ctx); err == nil {
		t.Fatal("not stopped")
	}
	if err := s.IndexBacklog(t.Context()); err != nil {
		t.Fatal(err)
	}
	var n, different int
	if err := s.db.QueryRow("SELECT count(*),count(DISTINCT run_id) FROM run_search WHERE run_search MATCH 'backlogword'").Scan(&n, &different); err != nil || n != runs || different != runs {
		t.Fatal(n, different, err)
	}
}
