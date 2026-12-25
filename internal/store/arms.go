package store

import (
	"context"
	"database/sql"
	"fmt"
)

// arm_pulls records every visit of a prompt step that resolved a pool to a
// concrete agent. reward stays NULL until the run is settled; unsettled pulls
// (e.g. cancelled runs) only count as tries.
const armsSchema = `
CREATE TABLE IF NOT EXISTS arm_pulls (
	id INTEGER PRIMARY KEY,
	pool TEXT NOT NULL,
	arm TEXT NOT NULL,
	run_id TEXT NOT NULL,
	flow TEXT NOT NULL,
	step TEXT NOT NULL,
	cost_usd REAL NOT NULL DEFAULT 0,
	reward REAL,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS arm_pulls_pool ON arm_pulls(pool, arm, run_id);
CREATE INDEX IF NOT EXISTS arm_pulls_run ON arm_pulls(run_id);
`

func migrateArms(db *sql.DB) error {
	if _, err := db.Exec(armsSchema); err != nil {
		return fmt.Errorf("migrate arm_pulls: %w", err)
	}
	return nil
}

// ArmPull is one row of arm_pulls.
type ArmPull struct {
	ID      int64
	Pool    string
	Arm     string
	RunID   string
	Flow    string
	Step    string
	CostUSD float64
	Reward  *float64
}

// ArmSummary aggregates an arm's history. A run counts as one pull per
// (run, pool, arm) however many times the arm was visited in it.
type ArmSummary struct {
	Arm       string
	Pulls     int     // settled runs
	RewardSum float64 // sum of settled per-run rewards
	Pending   int     // unsettled pulls of runs still running
	Unsettled int     // unsettled pulls of runs that ended
	Waiting   int     // those of them that won, and are settled once promoted
	CostUSD   float64 // total cost attributed to the arm (settled or not)
}

// RecordPull inserts a pull and returns its id.
func (s *Store) RecordPull(ctx context.Context, p ArmPull) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO arm_pulls(pool, arm, run_id, flow, step, cost_usd, created_at) VALUES(?,?,?,?,?,?,?)`,
		p.Pool, p.Arm, p.RunID, p.Flow, p.Step, p.CostUSD, now())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// AddPullCost adds cost to a pull.
func (s *Store) AddPullCost(ctx context.Context, id int64, cost float64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE arm_pulls SET cost_usd = cost_usd + ? WHERE id = ?`, cost, id)
	return err
}

// SetRunReward settles every pull of arm in pool made by run.
func (s *Store) SetRunReward(ctx context.Context, runID, pool, arm string, reward float64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE arm_pulls SET reward = ? WHERE run_id = ? AND pool = ? AND arm = ?`, reward, runID, pool, arm)
	return err
}

// ArmStats summarizes pool's arms, in the order given; arms with no history
// get zero rows. Arms in the database but not listed are omitted.
func (s *Store) ArmStats(ctx context.Context, pool string, arms []string) ([]ArmSummary, error) {
	return s.ArmStatsForClass(ctx, pool, arms, "")
}

func (s *Store) ArmStatsForClass(ctx context.Context, pool string, arms []string, class string) ([]ArmSummary, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT arm, COUNT(reward), COALESCE(SUM(reward), 0), SUM(running), COUNT(*)-COUNT(reward)-SUM(running), COALESCE(SUM(waiting), 0), SUM(cost)
		FROM (
			SELECT p.arm, MAX(p.reward) AS reward, SUM(p.cost_usd) AS cost,
				CASE WHEN MAX(p.reward) IS NULL AND r.status = 'running' THEN 1 ELSE 0 END AS running,
				MAX(p.reward IS NULL AND r.status='succeeded' AND c.winner AND i.reward_mode IN ('promoted','verified','improvement')
					AND (i.cost_weight=0 OR i.cost_known)) AS waiting
			FROM arm_pulls p LEFT JOIN runs r ON r.id = p.run_id LEFT JOIN invocations i ON i.pull_id=p.id
			LEFT JOIN run_profiles f ON f.run_id=p.run_id
			LEFT JOIN candidates c ON c.run_id=i.run_id AND c.seq=i.seq AND c.branch_index=i.branch_index
 WHERE p.pool = ? AND coalesce(f.holdout,0)=0 AND (?='' OR f.task_class=?)
			GROUP BY p.arm,p.run_id,CASE WHEN i.branch_index>=0 AND i.reward_mode!='run' THEN p.id ELSE 0 END
		)
		GROUP BY arm`, pool, class, class)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	by := map[string]ArmSummary{}
	for rows.Next() {
		var a ArmSummary
		if err := rows.Scan(&a.Arm, &a.Pulls, &a.RewardSum, &a.Pending, &a.Unsettled, &a.Waiting, &a.CostUSD); err != nil {
			return nil, err
		}
		by[a.Arm] = a
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]ArmSummary, len(arms))
	for i, arm := range arms {
		out[i] = by[arm]
		out[i].Arm = arm
	}
	return out, nil
}

// RunPulls returns the pulls made by a run, in order.
func (s *Store) RunPulls(ctx context.Context, runID string) ([]ArmPull, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, pool, arm, run_id, flow, step, cost_usd, reward FROM arm_pulls WHERE run_id = ? ORDER BY id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ArmPull
	for rows.Next() {
		var p ArmPull
		var r sql.NullFloat64
		if err := rows.Scan(&p.ID, &p.Pool, &p.Arm, &p.RunID, &p.Flow, &p.Step, &p.CostUSD, &r); err != nil {
			return nil, err
		}
		if r.Valid {
			p.Reward = &r.Float64
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
