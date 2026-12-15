package store

import (
	"context"
	"database/sql"
	"fmt"
	"math"
)

// The reward policy and normalization range belong to the original call.
// A later edit to a pool must not change the meaning of a pending decision.
func settleDecision(ctx context.Context, tx *sql.Tx, target string) error {
	var id int64
	var mode string
	var minimize bool
	var penalty float64
	var before, after, lo, hi sql.NullFloat64
	err := tx.QueryRowContext(ctx, `SELECT i.pull_id,i.reward_mode,e.minimize,i.cost_weight*i.cost_usd,
 p.score,m.score,r.low,r.high
 FROM experiment_attempts a JOIN experiments e ON e.name=a.experiment
 JOIN invocations i USING(run_id,seq,branch_index)
 LEFT JOIN reward_ranges r ON r.pull_id=i.pull_id
 LEFT JOIN measurements m ON m.experiment=e.name AND m.attempt=a.id
 LEFT JOIN measurements p ON p.experiment=e.name AND p.attempt=a.parent
 WHERE a.id=? AND i.reward_mode IN ('promoted','verified','improvement')
 AND (i.cost_weight=0 OR i.cost_known)`, target).Scan(&id, &mode, &minimize, &penalty, &before, &after, &lo, &hi)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	reward := 1.0
	if mode != "promoted" {
		if !before.Valid || !after.Valid || !lo.Valid || !hi.Valid || hi.Float64 <= lo.Float64 {
			return fmt.Errorf("incomplete baseline measurements or reward bounds for %s", target)
		}
		span := hi.Float64 - lo.Float64
		if mode == "verified" {
			reward = (after.Float64 - lo.Float64) / span
			if minimize {
				reward = 1 - reward
			}
		} else {
			reward = (after.Float64 - before.Float64) / span
			if minimize {
				reward = -reward
			}
		}
		reward = math.Max(0, math.Min(1, reward))
	}
	_, err = tx.ExecContext(ctx, "UPDATE arm_pulls SET reward=? WHERE id=? AND reward IS NULL", reward-penalty, id)
	return err
}
