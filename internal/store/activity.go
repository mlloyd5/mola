package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// This table is ephemeral. Steps and candidates remain the historical record.
const activitySchema = `
CREATE INDEX IF NOT EXISTS runs_active ON runs(started_at) WHERE status='running';
CREATE TABLE IF NOT EXISTS run_activity (
	run_id TEXT PRIMARY KEY REFERENCES runs(id),
	seq INTEGER NOT NULL,
	step TEXT NOT NULL,
	kind TEXT NOT NULL,
	visit INTEGER NOT NULL,
	started_at TEXT NOT NULL,
	heartbeat INTEGER NOT NULL
);
CREATE TRIGGER IF NOT EXISTS clear_run_activity AFTER UPDATE OF status ON runs
WHEN NEW.status != 'running'
BEGIN
	DELETE FROM run_activity WHERE run_id=NEW.id;
END;
`

// Activity intentionally does not contain prompts, event payloads or outputs.
type Activity struct {
	RunID         string    `json:"run_id"`
	Flow          string    `json:"flow"`
	State         string    `json:"state"`
	StartedAt     time.Time `json:"started_at"`
	Completed     int       `json:"completed_steps"`
	CostUSD       float64   `json:"cost_usd"`
	Seq           int       `json:"seq,omitempty"`
	Step          string    `json:"step,omitempty"`
	Kind          string    `json:"kind,omitempty"`
	Visit         int       `json:"visit,omitempty"`
	StepStartedAt time.Time `json:"step_started_at,omitzero"`
	Heartbeat     time.Time `json:"-"` // the worker's last sign of life, if any
}

const HeartbeatInterval = 10 * time.Second

// Stopping is the state of a run that was asked to stop and hasn't yet.
const Stopping = "stopping"

func (s *Store) StartStep(ctx context.Context, id string, seq int, step, kind string, visit int, started time.Time) error {
	// Update rather than replace the row, or a stop requested during the last
	// step would be forgotten.
	res, err := s.db.ExecContext(ctx, `INSERT INTO run_activity(run_id,seq,step,kind,visit,started_at,heartbeat)
 SELECT id,?,?,?,?,?,? FROM runs WHERE id=? AND status='running'
 AND NOT EXISTS(SELECT 1 FROM inbox WHERE run_id=? AND state!='running')
 ON CONFLICT(run_id) DO UPDATE SET seq=excluded.seq,step=excluded.step,kind=excluded.kind,visit=excluded.visit,
 started_at=excluded.started_at,heartbeat=excluded.heartbeat`, seq, step, kind, visit, started.UTC().Format(ts), started.Unix(), id, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return fmt.Errorf("run no longer active")
	}
	return nil
}

// ReconcileManual never touches a delivery or retries work. Use only after
// confirming that a stale worker has stopped and its effects are accounted for.
func (s *Store) ReconcileManual(ctx context.Context, id string) error {
	cutoff := time.Now().Add(-lease)
	res, err := s.db.ExecContext(ctx, `UPDATE runs SET status='failed',finished_at=?,error='interrupted; reconciled by operator'
 WHERE id=? AND status='running' AND unixepoch(started_at)<?
 AND NOT EXISTS(SELECT 1 FROM inbox WHERE run_id=?)
 AND NOT EXISTS(SELECT 1 FROM run_activity WHERE run_id=? AND heartbeat>=?)`, now(), id, cutoff.Unix(), id, id, cutoff.Unix())
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return fmt.Errorf("expected a stale manual run with no heartbeat for over %s", lease)
	}
	return nil
}

// Heartbeat keeps a run's lease and reports whether the operator asked it to
// stop. The worker reads the request here because it may own other runs too,
// so a signal to its process would end them all.
func (s *Store) Heartbeat(ctx context.Context, id string) (stop bool, err error) {
	if _, err := s.db.ExecContext(ctx, "UPDATE inbox SET deadline=? WHERE run_id=? AND state='running'", time.Now().Add(lease).Unix(), id); err != nil {
		return false, err
	}
	err = s.db.QueryRowContext(ctx, `UPDATE run_activity SET heartbeat=? WHERE run_id=? RETURNING stop_requested`, time.Now().Unix(), id).Scan(&stop)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil // no step has started
	}
	return stop, err
}

// RequestStop asks the worker of a run to stop it at its next heartbeat. It
// can't tell whether that worker is still alive.
func (s *Store) RequestStop(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, "UPDATE run_activity SET stop_requested=1 WHERE run_id=?", id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return fmt.Errorf("run %s has no step in progress to stop; check it with mola show", id)
	}
	return nil
}

// Active lists all unfinished runs. Stale doesn't mean dead: a suspended
// process or a busy database can delay the heartbeat. Never reclaim work here.
func (s *Store) Active(ctx context.Context) ([]Activity, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.id,r.flow,r.started_at,r.steps,r.cost_usd,
		coalesce(a.seq,0),coalesce(a.step,''),coalesce(a.kind,''),coalesce(a.visit,0),
		coalesce(a.started_at,''),coalesce(a.heartbeat,0),coalesce(a.stop_requested,0)
		FROM runs r LEFT JOIN run_activity a ON a.run_id=r.id
		WHERE r.status='running' ORDER BY r.started_at,r.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Activity{}
	for rows.Next() {
		var a Activity
		var start, stepStart string
		var heartbeat int64
		var stop bool
		if err := rows.Scan(&a.RunID, &a.Flow, &start, &a.Completed, &a.CostUSD, &a.Seq, &a.Step, &a.Kind, &a.Visit, &stepStart, &heartbeat, &stop); err != nil {
			return nil, err
		}
		a.StartedAt, _ = time.Parse(ts, start)
		a.StepStartedAt, _ = time.Parse(ts, stepStart)
		if heartbeat != 0 {
			a.Heartbeat = time.Unix(heartbeat, 0)
		}
		switch {
		case heartbeat == 0:
			a.State = "unverified"
		case time.Since(time.Unix(heartbeat, 0)) > 3*HeartbeatInterval:
			a.State = "stale"
		case stop:
			a.State = Stopping // asked to, and its worker will hear of it
		case a.Seq <= a.Completed:
			a.State = "finishing"
		default:
			a.State = "running"
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
