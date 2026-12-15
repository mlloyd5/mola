// Package store persists trigger cursors, seen events and run history in SQLite.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// Run statuses.
const (
	StatusRunning   = "running"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusLimit     = "limit"   // stopped by max_steps / max_cost_usd / max_duration / max_visits
	StatusPlateau   = "plateau" // score patience exhausted
)

type Store struct{ db *sql.DB }

type Run struct {
	ID         string
	Flow       string
	EventID    string
	Event      string // JSON
	Status     string
	Error      string
	CostUSD    float64
	Steps      int
	StartedAt  time.Time
	FinishedAt *time.Time
}

type StepRecord struct {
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
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema + candidateSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if err := migrateArms(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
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
	_, err := s.db.ExecContext(ctx, `INSERT INTO runs(id, flow, event_id, event, status, started_at) VALUES(?,?,?,?,?,?)`,
		r.ID, r.Flow, r.EventID, r.Event, r.Status, r.StartedAt.UTC().Format(ts))
	return err
}

func (s *Store) FinishRun(ctx context.Context, r *Run) error {
	_, err := s.db.ExecContext(ctx, `UPDATE runs SET status = ?, error = ?, cost_usd = ?, steps = ?, finished_at = ? WHERE id = ?`,
		r.Status, r.Error, r.CostUSD, r.Steps, r.FinishedAt.UTC().Format(ts), r.ID)
	return err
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
		st.RunID, st.Seq, st.Step, st.Kind, st.Status, st.Next, st.Output, st.Score, st.CostUSD, st.Error,
		st.StartedAt.UTC().Format(ts), st.FinishedAt.UTC().Format(ts))
	if err != nil {
		return err
	}
	if err := insertCandidates(ctx, tx, st, candidates); err != nil {
		return err
	}
	return tx.Commit()
}

// ListRuns returns the most recent runs, optionally filtered by flow.
func (s *Store) ListRuns(ctx context.Context, flow string, limit int) ([]Run, error) {
	q := `SELECT id, flow, event_id, event, status, error, cost_usd, steps, started_at, finished_at FROM runs`
	var args []any
	if flow != "" {
		q += ` WHERE flow = ?`
		args = append(args, flow)
	}
	q += ` ORDER BY started_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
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

// LookupRun resolves a full id or unique prefix without loading step outputs.
func (s *Store) LookupRun(ctx context.Context, id string) (*Run, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, flow, event_id, event, status, error, cost_usd, steps, started_at, finished_at
		FROM runs WHERE id LIKE ? || '%' LIMIT 2`, id)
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
	return runs[0], nil
}

// GetRun returns a run (by full id or unique prefix) and its steps.
func (s *Store) GetRun(ctx context.Context, id string) (*Run, []StepRecord, error) {
	r, err := s.LookupRun(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	srows, err := s.db.QueryContext(ctx, `SELECT run_id, seq, step, kind, status, next, output, score, cost_usd, error, started_at, finished_at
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
		if err := srows.Scan(&st.RunID, &st.Seq, &st.Step, &st.Kind, &st.Status, &st.Next, &st.Output, &score, &st.CostUSD, &st.Error, &start, &fin); err != nil {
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

func scanRun(sc scanner) (*Run, error) {
	var r Run
	var start string
	var fin sql.NullString
	if err := sc.Scan(&r.ID, &r.Flow, &r.EventID, &r.Event, &r.Status, &r.Error, &r.CostUSD, &r.Steps, &start, &fin); err != nil {
		return nil, err
	}
	r.StartedAt, _ = time.Parse(ts, start)
	if fin.Valid {
		t, _ := time.Parse(ts, fin.String)
		r.FinishedAt = &t
	}
	return &r, nil
}
