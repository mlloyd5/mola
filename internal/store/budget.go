package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

const budgetSchema = `
CREATE TABLE IF NOT EXISTS objective_runs(
 run_id TEXT PRIMARY KEY,objective TEXT NOT NULL,max_runs INTEGER NOT NULL,
 max_cost REAL NOT NULL,reserve REAL NOT NULL
);
CREATE INDEX IF NOT EXISTS objective_key ON objective_runs(objective);
`

var ErrBudget = errors.New("objective limit")

type Budget struct {
	Objective string  `json:"objective_sha256"`
	MaxRuns   int     `json:"max_runs"`
	MaxCost   float64 `json:"max_cost_usd"`
	Reserve   float64 `json:"reserve_usd"`
	Runs      int     `json:"runs"`
	Spent     float64 `json:"reported_usd"`
	Reserved  float64 `json:"reserved_usd"`
	Unknown   int     `json:"unpriced"`
}

type budgetReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readBudget(ctx context.Context, db budgetReader, id string) (Budget, error) {
	var b Budget
	err := db.QueryRowContext(ctx, `SELECT r.objective,r.max_runs,r.max_cost,r.reserve,
 COUNT(DISTINCT o.run_id),coalesce(sum(i.cost_usd),0),
 SUM(CASE WHEN i.outcome='running' THEN o.reserve ELSE 0 END),
 SUM(CASE WHEN i.outcome!='running' AND i.cost_known=0 THEN 1 ELSE 0 END)
 FROM objective_runs r JOIN objective_runs o ON o.objective=r.objective
 LEFT JOIN invocations i ON i.run_id=o.run_id WHERE r.run_id=? GROUP BY r.run_id`, id).
		Scan(&b.Objective, &b.MaxRuns, &b.MaxCost, &b.Reserve, &b.Runs, &b.Spent, &b.Reserved, &b.Unknown)
	if err == sql.ErrNoRows {
		return Budget{}, nil
	}
	return b, err
}

func (s *Store) Budget(ctx context.Context, id string) (Budget, error) {
	return readBudget(ctx, s.db, id)
}

func (b Budget) Check() error {
	if b.MaxCost > 0 && (b.Unknown > 0 || b.Spent+b.Reserved > b.MaxCost+1e-9) {
		return fmt.Errorf("%w: spent %.4f, reserved %.4f, unpriced calls %d (max %.4f)", ErrBudget, b.Spent, b.Reserved, b.Unknown, b.MaxCost)
	}
	return nil
}

// Use the first admission's policy for all later events, including retries.
// A rejected admission does not consume a run slot.
func (s *Store) Admit(ctx context.Context, id string, policy Budget) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, "INSERT INTO objective_runs VALUES(?,?,?,?,?)", id, policy.Objective, policy.MaxRuns, policy.MaxCost, policy.Reserve)
	if err != nil {
		return err
	}
	var changed int
	err = tx.QueryRowContext(ctx, `SELECT count(*) FROM objective_runs WHERE objective=? AND (max_runs!=? OR max_cost!=? OR reserve!=?)`, policy.Objective, policy.MaxRuns, policy.MaxCost, policy.Reserve).Scan(&changed)
	if err != nil {
		return err
	}
	if changed != 0 {
		return fmt.Errorf("%w: policy differs from prior runs", ErrBudget)
	}
	b, err := readBudget(ctx, tx, id)
	if err != nil {
		return err
	}
	if b.MaxRuns > 0 && b.Runs > b.MaxRuns {
		return fmt.Errorf("%w: max_objective_runs %d", ErrBudget, b.MaxRuns)
	}
	if err = b.Check(); err != nil {
		return err
	}
	if b.MaxCost > 0 && b.Spent+b.Reserved >= b.MaxCost {
		return fmt.Errorf("%w: max_objective_cost_usd %.4f", ErrBudget, b.MaxCost)
	}
	return tx.Commit()
}
