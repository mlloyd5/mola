// Package store persists trigger cursors, seen events and run history in SQLite.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/secret"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Run statuses.
const (
	StatusRunning   = "running"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusLimit     = "limit"   // stopped by max_steps / max_cost_usd / max_duration / max_visits
	StatusPlateau   = "plateau" // score patience exhausted
)

type Store struct {
	db *sql.DB
	// Secrets redacts free text on its way into the database. Open covers the
	// process environment; set it before use to add project settings.
	Secrets *secret.Scanner
}

type Profile struct {
	Description string   `json:"description,omitempty"`
	TaskClass   string   `json:"task_class,omitempty"`
	Constraints []string `json:"constraints,omitempty"`
	Holdout     bool     `json:"holdout"`
}

type Run struct {
	Profile    Profile
	ID         string
	Flow       string
	EventID    string
	Event      string // JSON
	Outer      string // the run that a step of started this one, or ""
	Status     string
	Error      string
	CostUSD    float64
	CostKnown  bool // every call has ended and reported its cost; only set on runs that were read
	Steps      int
	StartedAt  time.Time
	FinishedAt *time.Time
}

type StepRecord struct {
	Judgment   string
	RunID      string
	Seq        int
	Step       string
	Kind       string
	Status     string // ok | error
	Next       string
	Output     string
	Score      *float64
	CostUSD    float64
	Error      string
	StartedAt  time.Time
	FinishedAt time.Time
}

const schema = `
CREATE TABLE IF NOT EXISTS cursors (
	flow TEXT PRIMARY KEY,
	value TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS seen (
	flow TEXT NOT NULL,
	event_id TEXT NOT NULL,
	seen_at TEXT NOT NULL,
	PRIMARY KEY (flow, event_id)
);
CREATE TABLE IF NOT EXISTS run_profiles(
 run_id TEXT PRIMARY KEY, description TEXT NOT NULL,task_class TEXT NOT NULL,
 constraints_json TEXT NOT NULL, holdout INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS runs (
	id TEXT PRIMARY KEY,
	flow TEXT NOT NULL,
	event_id TEXT NOT NULL,
	event TEXT NOT NULL,
	status TEXT NOT NULL,
	error TEXT NOT NULL DEFAULT '',
	cost_usd REAL NOT NULL DEFAULT 0,
	steps INTEGER NOT NULL DEFAULT 0,
	started_at TEXT NOT NULL,
	finished_at TEXT
);
CREATE INDEX IF NOT EXISTS runs_flow ON runs(flow, started_at);
CREATE TABLE IF NOT EXISTS judgments(run_id TEXT NOT NULL,seq INTEGER NOT NULL,output TEXT NOT NULL,PRIMARY KEY(run_id,seq));
CREATE TABLE IF NOT EXISTS steps (
	run_id TEXT NOT NULL,
	seq INTEGER NOT NULL,
	step TEXT NOT NULL,
	kind TEXT NOT NULL,
	status TEXT NOT NULL,
	next TEXT NOT NULL,
	output TEXT NOT NULL,
	score REAL,
	cost_usd REAL NOT NULL,
	error TEXT NOT NULL,
	started_at TEXT NOT NULL,
	finished_at TEXT NOT NULL,
	PRIMARY KEY (run_id, seq)
);
`

// Open opens (and creates) the database at path.
func Open(path string) (*Store, error) {
	s, err := open(path)
	return s, openError(err)
}

func open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// SQLite otherwise creates new files as 0666 minus the user umask.
	if path != ":memory:" {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err == nil {
			if err = f.Close(); err != nil {
				return nil, err
			}
		} else if !os.IsExist(err) {
			return nil, err
		}
	}
	// SQLite decodes %XX in a URI's path and ends it at ? or #.
	uri := strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(path)
	db, err := sql.Open("sqlite", "file:"+uri+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := createTables(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := migrate(db, migrations); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, Secrets: secret.New(os.Environ(), nil)}, nil
}

// createTables adds whatever tables the file lacks. Workers started together
// in a new project can find the file locked while one of them switches it to
// WAL, and SQLite fails that without waiting, so it tries again while busy.
func createTables(db *sql.DB) error {
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err := db.Exec(schema + candidateSchema + activitySchema + experimentSchema + inboxSchema + invocationSchema + budgetSchema + reviewSchema + attentionSchema + councilSchema)
		if err != nil {
			err = fmt.Errorf("create tables: %w", err)
		} else {
			err = migrateArms(db)
		}
		if !busy(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// openError says what to do about a state directory that can't be written.
func openError(err error) error {
	var e *sqlite.Error
	if errors.As(err, &e) && (e.Code()&0xff == sqlite3.SQLITE_CANTOPEN || e.Code()&0xff == sqlite3.SQLITE_READONLY) || errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("can't use mola.db: even reading needs write access to the state directory, which an agent's sandbox may block: %w", err)
	}
	return err
}

func busy(err error) bool {
	var e *sqlite.Error
	return errors.As(err, &e) && e.Code()&0xff == sqlite3.SQLITE_BUSY
}

func (s *Store) Close() error { return s.db.Close() }

const ts = time.RFC3339Nano

func now() string { return time.Now().UTC().Format(ts) }

// Cursor returns the stored trigger cursor for a flow ("" if none).
func (s *Store) Cursor(ctx context.Context, flow string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM cursors WHERE flow = ?`, flow).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func (s *Store) SetCursor(ctx context.Context, flow, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO cursors(flow, value, updated_at) VALUES(?,?,?)
		ON CONFLICT(flow) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, flow, value, now())
	return err
}

// MarkSeen records an event and reports whether it was new.
func (s *Store) MarkSeen(ctx context.Context, flow, eventID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO seen(flow, event_id, seen_at) VALUES(?,?,?)`, flow, eventID, now())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *Store) CreateRun(ctx context.Context, r *Run) error {
	return s.StartRun(ctx, r, "")
}

func (s *Store) StartRun(ctx context.Context, r *Run, token string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if token != "" {
		res, err := tx.ExecContext(ctx, `UPDATE inbox SET state='running',run_id=?,deadline=? WHERE token=? AND flow=? AND event_id=? AND state='claimed' AND deadline>?`, r.ID, time.Now().Add(lease).Unix(), token, r.Flow, r.EventID, time.Now().Unix())
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return errors.New("delivery lease lost before start")
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO runs(id, flow, event_id, event, outer_run, status, started_at) VALUES(?,?,?,?,?,?,?)`,
		r.ID, r.Flow, r.EventID, s.Secrets.RedactJSON(r.Event), r.Outer, r.Status, r.StartedAt.UTC().Format(ts))
	if err != nil {
		return err
	}
	constraints, err := json.Marshal(r.Profile.Constraints)
	if err != nil {
		return err
	}
	saved := s.Secrets.RedactJSON(string(constraints))
	// A whole-array credential becomes a marker. Keep the []string contract
	// used by LookupRun and handoffs.
	if strings.HasPrefix(saved, `"`) {
		saved = "[" + saved + "]"
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO run_profiles VALUES(?,?,?,?,?)", r.ID, s.Secrets.Redact(r.Profile.Description), r.Profile.TaskClass, saved, r.Profile.Holdout)
	if err != nil {
		return err
	}
	// This version indexes the run's text as it is saved.
	if _, err = tx.ExecContext(ctx, "DELETE FROM search_backlog WHERE run_id=?", r.ID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) FinishRun(ctx context.Context, r *Run) error {
	return s.Finalize(ctx, r, nil, false, nil)
}

// Finalize commits status, settlement and delivery outcome together.
func (s *Store) Finalize(ctx context.Context, r *Run, rewards map[int64]float64, interrupted bool, accepted *Acceptance) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE runs SET status=?,error=?,cost_usd=?,steps=?,finished_at=? WHERE id=? AND status='running'
 AND NOT EXISTS(SELECT 1 FROM inbox WHERE run_id=? AND state='review')`,
		r.Status, s.Secrets.Redact(r.Error), r.CostUSD, r.Steps, r.FinishedAt.UTC().Format(ts), r.ID, r.ID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return errors.New("run is no longer active")
	}
	for id, reward := range rewards {
		res, err = tx.ExecContext(ctx, "UPDATE arm_pulls SET reward=? WHERE id=? AND run_id=? AND reward IS NULL", reward, id, r.ID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return fmt.Errorf("invalid pull %d", id)
		}
	}
	outcome := "done"
	if interrupted {
		outcome = "review"
	}
	if _, err = tx.ExecContext(ctx, "UPDATE inbox SET state=?,deadline=0,token='' WHERE run_id=? AND state='running'", outcome, r.ID); err != nil {
		return err
	}
	if accepted != nil {
		if err := forgetMerge(ctx, tx, r.ID); err != nil {
			return err
		}
		if err := addAcceptance(ctx, tx, *accepted); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// AddStep commits a step and all its candidate evidence together.
func (s *Store) AddStep(ctx context.Context, st *StepRecord, candidates ...Candidate) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO steps(run_id, seq, step, kind, status, next, output, score, cost_usd, error, started_at, finished_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		st.RunID, st.Seq, st.Step, st.Kind, st.Status, st.Next, s.Secrets.RedactJSON(st.Output), st.Score, st.CostUSD, s.Secrets.Redact(st.Error),
		st.StartedAt.UTC().Format(ts), st.FinishedAt.UTC().Format(ts))
	if err != nil {
		return err
	}
	if st.Judgment != "" {
		if _, err = tx.ExecContext(ctx, "INSERT INTO judgments VALUES(?,?,?)", st.RunID, st.Seq, s.Secrets.RedactJSON(st.Judgment)); err != nil {
			return err
		}
	}
	// Keep the live counters consistent with completed step evidence.
	if _, err := tx.ExecContext(ctx, `UPDATE runs SET steps=?,cost_usd=cost_usd+? WHERE id=? AND status='running'`, st.Seq, st.CostUSD, st.RunID); err != nil {
		return err
	}
	if err := s.insertCandidates(ctx, tx, st, candidates); err != nil {
		return err
	}
	if _, err := s.indexSteps(ctx, tx, st.RunID, st.Seq); err != nil {
		return err
	}
	return tx.Commit()
}

// ListRuns returns the newest runs, only those of flow if it isn't "". viewer is
// the run that asks, or "" for the operator: holdout runs other than itself are
// hidden from it.
func (s *Store) ListRuns(ctx context.Context, flow, viewer string, limit int) ([]Run, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+runColumns+` FROM runs r WHERE (?1='' OR flow=?1)
 AND (?2='' OR id=?2 OR NOT EXISTS(SELECT 1 FROM run_profiles WHERE run_id=r.id AND holdout))
 ORDER BY started_at DESC LIMIT ?3`, flow, viewer, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// RunFlow is the flow of the run with this full id, or "" if there is none.
func (s *Store) RunFlow(ctx context.Context, id string) (flow string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT flow FROM runs WHERE id = ?`, id).Scan(&flow)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return flow, err
}

// LookupRun resolves a full id or unique prefix without loading step outputs.
func (s *Store) LookupRun(ctx context.Context, id string) (*Run, error) {
	if id == "" { // else it is a prefix of every ID
		return nil, errors.New("the run id is empty; mola runs lists the runs")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+runColumns+`
		FROM runs r WHERE substr(id,1,length(?))=? LIMIT 2`, id, id)
	if err != nil {
		return nil, err
	}
	var runs []*Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		runs = append(runs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	switch len(runs) {
	case 0:
		return nil, fmt.Errorf("run %q not found", id)
	case 2:
		return nil, fmt.Errorf("run id %q is ambiguous", id)
	}
	r := runs[0]
	var constraints string
	err = s.db.QueryRowContext(ctx, "SELECT description,task_class,constraints_json,holdout FROM run_profiles WHERE run_id=?", r.ID).
		Scan(&r.Profile.Description, &r.Profile.TaskClass, &constraints, &r.Profile.Holdout)
	if err == sql.ErrNoRows {
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal([]byte(constraints), &r.Profile.Constraints); err != nil {
		return nil, err
	}
	return r, nil
}

// GetRun returns a run (by full id or unique prefix) and its steps.
func (s *Store) GetRun(ctx context.Context, id string) (*Run, []StepRecord, error) {
	r, err := s.LookupRun(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	srows, err := s.db.QueryContext(ctx, `SELECT run_id, seq, step, kind, status, next, output, score, cost_usd, error, started_at, finished_at,coalesce((SELECT output FROM judgments j WHERE j.run_id=steps.run_id AND j.seq=steps.seq),'')
		FROM steps WHERE run_id = ? ORDER BY seq`, r.ID)
	if err != nil {
		return nil, nil, err
	}
	defer srows.Close()
	var steps []StepRecord
	for srows.Next() {
		var st StepRecord
		var score sql.NullFloat64
		var start, fin string
		if err := srows.Scan(&st.RunID, &st.Seq, &st.Step, &st.Kind, &st.Status, &st.Next, &st.Output, &score, &st.CostUSD, &st.Error, &start, &fin, &st.Judgment); err != nil {
			return nil, nil, err
		}
		if score.Valid {
			st.Score = &score.Float64
		}
		st.StartedAt, _ = time.Parse(ts, start)
		st.FinishedAt, _ = time.Parse(ts, fin)
		steps = append(steps, st)
	}
	return r, steps, srows.Err()
}

type scanner interface{ Scan(...any) error }

// runColumns are what scanRun reads from runs r.
const runColumns = `r.id,r.flow,r.event_id,r.event,r.outer_run,r.status,r.error,r.cost_usd,r.steps,r.started_at,r.finished_at,
 NOT EXISTS(SELECT 1 FROM invocations i WHERE i.run_id=r.id AND NOT i.cost_known)`

func scanRun(sc scanner) (*Run, error) {
	var r Run
	var start string
	var fin sql.NullString
	if err := sc.Scan(&r.ID, &r.Flow, &r.EventID, &r.Event, &r.Outer, &r.Status, &r.Error, &r.CostUSD, &r.Steps, &start, &fin, &r.CostKnown); err != nil {
		return nil, err
	}
	r.StartedAt, _ = time.Parse(ts, start)
	if fin.Valid {
		t, _ := time.Parse(ts, fin.String)
		r.FinishedAt = &t
	}
	return &r, nil
}
