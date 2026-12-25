package store

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/secret"
)

// oldDatabase writes a database as Mola left it before migrations existed,
// with one finished run.
func oldDatabase(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mola.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		schema + candidateSchema + activitySchema + experimentSchema + inboxSchema + invocationSchema + budgetSchema + reviewSchema + attentionSchema,
		"INSERT INTO runs(id,flow,event_id,event,status,started_at) VALUES('old','f','e','{}','running','2026-01-01T00:00:00Z')",
		"INSERT INTO invocations(run_id,seq,branch_index,step,agent,harness,model,prompt_sha256,agent_sha256,reward_mode,cost_weight,started_at) VALUES('old',1,-1,'s','a','echo','','h','','',0,'2026-01-01T00:00:00Z')",
		"UPDATE invocations SET outcome='error',cost_usd=2,cost_known=1",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestMigrateOldDatabaseFromManyProcesses(t *testing.T) {
	path := oldDatabase(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			s, err := Open(path)
			if err != nil {
				t.Error(err)
				return
			}
			defer s.Close()
			calls, err := s.Invocations(t.Context(), "old")
			if err != nil || len(calls) != 1 || calls[0].Outcome != "error" || calls[0].Cost != 2 || calls[0].SessionID != "" || calls[0].Denials != nil {
				t.Errorf("%+v %v", calls, err)
			}
		})
	}
	wg.Wait()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != len(migrations) {
		t.Fatal(version, err)
	}
}

// Candidates from before say nothing about filters, which isn't the same as that
// there were none.
func TestCandidatesOfAnOlderMola(t *testing.T) {
	for version := range len(migrations) {
		path := oldDatabase(t)
		db, err := sql.Open("sqlite", "file:"+path)
		if err != nil {
			t.Fatal(err)
		}
		if err := migrate(db, migrations[:version]); err != nil {
			t.Fatal(err)
		}
		for _, q := range []string{
			"INSERT INTO steps(run_id,seq,step,kind,status,next,output,error,cost_usd,started_at,finished_at) VALUES('old',1,'s','parallel','ok','','','',0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')",
			"INSERT INTO candidates(run_id,seq,branch_index,selection,winner,agent,harness,model,output,error,cost_usd,workdir,backend,repo,worktree,branch,base_commit,head_commit,checkout_state) VALUES('old',1,0,'all',0,'a','echo','','','',0,'','git','','','','','','clean')",
			"INSERT INTO candidate_repos(run_id,seq,branch_index,name,backend,repo,worktree,branch,base_commit,head_commit,checkout_state) VALUES('old',1,0,'lib','git','','','','','','clean')",
		} {
			if _, err := db.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
		db.Close()
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		cs, err := s.RunCandidates(t.Context(), "old")
		if err != nil || len(cs) != 1 || len(cs[0].Repos) != 1 || cs[0].Filters != nil || cs[0].Repos[0].Filters != nil {
			t.Errorf("version %d: %+v %v", version, cs, err)
		}
		s.Close()
	}
}

func TestFailedMigrationChangesNothing(t *testing.T) {
	path := oldDatabase(t)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	steps := []string{"CREATE TABLE first(x)", "CREATE TABLE second(x); SELECT missing FROM nowhere"}
	if err := migrate(db, steps); err == nil || !strings.Contains(err.Error(), "to version 2") {
		t.Fatal(err)
	}
	var version, tables int
	if err := db.QueryRow("SELECT (SELECT user_version FROM pragma_user_version),(SELECT count(*) FROM sqlite_schema WHERE name IN ('first','second'))").Scan(&version, &tables); err != nil || version != 0 || tables != 0 {
		t.Fatal(version, tables, err)
	}
	// The connection must be usable again, and only missing steps may run.
	for _, steps := range [][]string{steps[:1], {"not run again", "CREATE TABLE second(x)"}, {"not run", "not run"}, nil} {
		if err := migrate(db, steps); err != nil {
			t.Fatal(err)
		}
	}
}

// started creates a running run whose first step has begun.
func started(t *testing.T, s *Store, id string) {
	t.Helper()
	at := time.Now()
	if err := s.CreateRun(t.Context(), &Run{ID: id, Flow: "f", Status: StatusRunning, StartedAt: at}); err != nil {
		t.Fatal(err)
	}
	if err := s.StartStep(t.Context(), id, 1, "s", "prompt", 1, at); err != nil {
		t.Fatal(err)
	}
}

func openT(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mola.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func TestStopRequestSurvivesTheNextStep(t *testing.T) {
	ctx := t.Context()
	s, _ := openT(t)
	beat := func(want bool) {
		t.Helper()
		if stop, err := s.Heartbeat(ctx, "r"); err != nil || stop != want {
			t.Fatal(stop, err)
		}
	}
	beat(false) // not started
	if err := s.RequestStop(ctx, "r"); err == nil {
		t.Fatal("stopped a run that isn't there")
	}
	started(t, s, "r")
	started(t, s, "other")
	beat(false)
	if err := s.RequestStop(ctx, "r"); err != nil {
		t.Fatal(err)
	}
	if err := s.StartStep(ctx, "r", 2, "next", "shell", 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	beat(true)
	if stop, err := s.Heartbeat(ctx, "other"); err != nil || stop {
		t.Fatal("stopped the wrong run", err)
	}
	if a, err := s.Active(ctx); err != nil || a[0].Seq != 2 || a[0].Step != "next" || a[0].Kind != "shell" {
		t.Fatal(a, err)
	}
}

func TestCallDetailsAreSavedRedacted(t *testing.T) {
	ctx := t.Context()
	s, _ := openT(t)
	const value = "fictional-canary-00123"
	s.Secrets = secret.New([]string{"DEMO_PASSWORD=" + value, `DEMO_CREDENTIALS=["Bash: x-long-enough"]`}, nil)
	started(t, s, "r")
	call := Invocation{RunID: "r", Seq: 1, Branch: -1, Step: "s", Agent: "a", Harness: "claude-code", PromptHash: "h", Prompt: "use " + value}
	if err := s.StartInvocation(ctx, call); err != nil {
		t.Fatal(err)
	}
	call.Outcome, call.SessionID, call.Turns, call.CacheRead, call.Estimated = "limit_turns", "s1", 30, 7, true
	call.Detail = strings.Repeat("é", maxDetail) + value
	call.Denials = []string{"Bash: x-long-enough"}
	if err := s.EndInvocation(ctx, call); err != nil {
		t.Fatal(err)
	}
	calls, err := s.Invocations(ctx, "r")
	if err != nil {
		t.Fatal(err)
	}
	got := calls[0]
	if got.Outcome != "limit_turns" || got.SessionID != "s1" || got.Turns != 30 || got.CacheRead != 7 || !got.Estimated || len(got.Denials) != 1 {
		t.Errorf("%+v", got)
	}
	if len(got.Detail) > maxDetail+10 || !strings.HasSuffix(got.Detail, "é…") {
		t.Errorf("detail not cut cleanly: %q", got.Detail[len(got.Detail)-20:])
	}
	prompts, err := s.Prompts(ctx, "r")
	if err != nil || prompts["h"] != "use [REDACTED:env DEMO_PASSWORD]" {
		t.Error(prompts, err)
	}
	seen, err := s.Timeline(ctx, "r")
	if err != nil || len(seen) != 2 || seen[0].Turns != 0 || seen[1].Status != "limit_turns" || seen[1].Turns != 30 || seen[1].Denied != 1 || seen[1].SessionID != "s1" || seen[1].Detail == "" {
		t.Errorf("%+v %v", seen, err)
	}
}

func TestPurgePrompts(t *testing.T) {
	ctx := t.Context()
	s, path := openT(t)
	started(t, s, "r")
	old, day := "marker-old ", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i, c := range []struct{ hash, text, at string }{
		{"old", strings.Repeat(old, 2000), "2026-11-30T23:59:59.9Z"},
		{"both", "marker-both", "2026-11-01T00:00:00Z"},
		{"both", "marker-both", "2026-12-01T00:00:00Z"}, // still in use on the day
		{"new", "marker-new", "2026-12-01T00:00:00.5Z"},
	} {
		if err := s.StartInvocation(ctx, Invocation{RunID: "r", Seq: i, PullID: int64(i + 1), PromptHash: c.hash, Prompt: c.text}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec("UPDATE invocations SET started_at=? WHERE seq=?", c.at, i); err != nil {
			t.Fatal(err)
		}
	}
	if n, size, err := s.CountPrompts(ctx, day); err != nil || n != 1 || size != int64(2000*len(old)) {
		t.Fatal(n, size, err)
	}
	if n, err := s.PurgePrompts(ctx, day); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	for _, file := range []string{path, path + "-wal"} {
		if b, err := os.ReadFile(file); err != nil || strings.Contains(string(b), "marker-old") {
			t.Errorf("%s still holds the text (%v)", filepath.Base(file), err)
		}
	}
	if left, err := s.Prompts(ctx, "r"); err != nil || len(left) != 2 {
		t.Fatal(left, err)
	}
	if n, err := s.PurgePrompts(ctx, time.Time{}); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if calls, err := s.Invocations(ctx, "r"); err != nil || len(calls) != 4 || calls[0].PromptHash != "old" {
		t.Fatal("lost a hash", calls, err)
	}
}

// Saving many prompts makes SQLite move rows between pages, which leaves old
// copies in the unused parts of pages that a delete alone doesn't clear.
func TestPurgeLeavesNoTextInUnusedSpace(t *testing.T) {
	ctx := t.Context()
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	marker := func(i int) string { return fmt.Sprintf("marker-%04d ", i) }
	for name, before := range map[string]time.Time{"all": {}, "before": day} {
		for _, size := range []int{5, 25, 400} {
			t.Run(fmt.Sprintf("%s/%d", name, size), func(t *testing.T) {
				s, path := openT(t)
				started(t, s, "r")
				for i := range 200 {
					hash := fmt.Sprintf("%x", sha256.Sum256([]byte(marker(i))))
					text := strings.Repeat(marker(i), 1+i*7%size)
					if err := s.StartInvocation(ctx, Invocation{RunID: "r", Seq: i, PromptHash: hash, Prompt: text}); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := s.db.Exec("UPDATE invocations SET started_at=CASE seq%2 WHEN 0 THEN '2026-11-01T00:00:00Z' ELSE '2026-12-02T00:00:00Z' END"); err != nil {
					t.Fatal(err)
				}
				if _, err := s.PurgePrompts(ctx, before); err != nil {
					t.Fatal(err)
				}
				saved, err := s.Prompts(ctx, "r")
				if err != nil || (len(saved) == 100) != (name == "before") {
					t.Fatal(len(saved), err)
				}
				var onDisk string
				for _, file := range []string{path, path + "-wal"} {
					b, err := os.ReadFile(file)
					if err != nil {
						t.Fatal(err)
					}
					onDisk += string(b)
				}
				for i := range 200 {
					if purged := name == "all" || i%2 == 0; purged == strings.Contains(onDisk, marker(i)) {
						t.Errorf("prompt %d: purged=%t, but on disk=%t", i, purged, purged)
					}
				}
			})
		}
	}
}

// One run may know a secret that another doesn't. Whichever saves a prompt
// first, the shared text must hide what either of them knows.
func TestSavedPromptHidesSecretsLearnedLater(t *testing.T) {
	ctx := t.Context()
	s, _ := openT(t)
	started(t, s, "r")
	text := "use first-canary-value and second-canary-value"
	for i, env := range [][]string{nil, {"FIRST_PASSWORD=first-canary-value"}, {"SECOND_PASSWORD=second-canary-value"}, nil} {
		s.Secrets = secret.New(env, nil)
		if err := s.StartInvocation(ctx, Invocation{RunID: "r", Seq: i, PromptHash: "h", Prompt: text}); err != nil {
			t.Fatal(err)
		}
	}
	saved, err := s.Prompts(ctx, "r")
	if want := "use [REDACTED:env FIRST_PASSWORD] and [REDACTED:env SECOND_PASSWORD]"; err != nil || saved["h"] != want {
		t.Fatalf("%q %v", saved["h"], err)
	}
}

func TestPurgeReportsACopyItCouldNotReach(t *testing.T) {
	ctx := t.Context()
	s, path := openT(t)
	started(t, s, "r")
	if err := s.StartInvocation(ctx, Invocation{RunID: "r", Seq: 1, PromptHash: "h", Prompt: "text"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("PRAGMA busy_timeout=50"); err != nil {
		t.Fatal(err)
	}
	reader, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	tx, err := reader.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow("SELECT count(*) FROM prompts").Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if n, err := s.PurgePrompts(ctx, time.Time{}); n != 1 || err == nil || !strings.Contains(err.Error(), "purge again") {
		t.Fatal(n, err)
	}
}
