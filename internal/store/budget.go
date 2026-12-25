package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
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
	err := db.QueryRowContext(ctx, `SELECT objective,max_runs,max_cost,reserve FROM objective_runs WHERE run_id=?`, id).
		Scan(&b.Objective, &b.MaxRuns, &b.MaxCost, &b.Reserve)
	if err == sql.ErrNoRows {
		return Budget{}, nil
	}
	if err != nil {
		return b, err
	}
	return b.used(ctx, db)
}

// used fills in what the runs of b's objective have used so far.
func (b Budget) used(ctx context.Context, db budgetReader) (Budget, error) {
	err := db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT o.run_id),coalesce(sum(i.cost_usd),0),
 coalesce(SUM(CASE WHEN i.outcome='running' THEN o.reserve ELSE 0 END),0),
 coalesce(SUM(CASE WHEN i.outcome!='running' AND i.cost_known=0 THEN 1 ELSE 0 END),0)
 FROM objective_runs o LEFT JOIN invocations i ON i.run_id=o.run_id WHERE o.objective=?`, b.Objective).
		Scan(&b.Runs, &b.Spent, &b.Reserved, &b.Unknown)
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
	if err := policy.admits(ctx, tx, 0); err != nil {
		return err
	}
	return tx.Commit()
}

// Refusal returns the ErrBudget that Admit would give one more run under policy,
// or nil. It writes nothing.
func (s *Store) Refusal(ctx context.Context, policy Budget) error {
	return policy.admits(ctx, s.db, 1)
}

// admits checks the policy against what its objective has used, with more runs
// than are recorded.
func (b Budget) admits(ctx context.Context, db budgetReader, more int) error {
	var was Budget
	err := db.QueryRowContext(ctx, `SELECT max_runs,max_cost,reserve FROM objective_runs WHERE objective=? AND (max_runs!=? OR max_cost!=? OR reserve!=?) ORDER BY rowid LIMIT 1`,
		b.Objective, b.MaxRuns, b.MaxCost, b.Reserve).Scan(&was.MaxRuns, &was.MaxCost, &was.Reserve)
	if err == nil {
		return b.changed(was)
	}
	if err != sql.ErrNoRows {
		return err
	}
	if b, err = b.used(ctx, db); err != nil {
		return err
	}
	if b.MaxRuns > 0 && b.Runs+more > b.MaxRuns {
		return fmt.Errorf("%w: max_objective_runs %d", ErrBudget, b.MaxRuns)
	}
	if err = b.Check(); err != nil {
		return err
	}
	if b.MaxCost > 0 && b.Spent+b.Reserved >= b.MaxCost {
		return fmt.Errorf("%w: max_objective_cost_usd %.4f", ErrBudget, b.MaxCost)
	}
	return nil
}

// changed explains the refusal of a run whose limits aren't those of the first
// run. What happened comes before the semicolon, what to do after it.
func (b Budget) changed(was Budget) error {
	var what []string
	for _, l := range []struct {
		name     string
		now, was float64
	}{
		{"max_objective_runs", float64(b.MaxRuns), float64(was.MaxRuns)},
		{"max_objective_cost_usd", b.MaxCost, was.MaxCost},
		{"reserve_usd", b.Reserve, was.Reserve},
	} {
		if l.now != l.was {
			what = append(what, fmt.Sprintf("%s was %v in the first run and is %v now", l.name, l.was, l.now))
		}
	}
	it := "it"
	if len(what) > 1 {
		it = "them"
	}
	return fmt.Errorf("%w: %s, but the first run for a piece of work fixes %s; put %s back, or start a new count with a new limits.objective_group",
		ErrBudget, strings.Join(what, ", and "), it, it)
}
