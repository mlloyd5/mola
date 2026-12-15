package store

import (
	"context"
	"database/sql"
	"fmt"
)

const reviewSchema = `
CREATE TABLE IF NOT EXISTS promotion_reviews(
 id INTEGER PRIMARY KEY, attempt TEXT NOT NULL REFERENCES experiment_attempts(id),
 source TEXT NOT NULL, outcome TEXT NOT NULL DEFAULT 'pending',
 stage TEXT NOT NULL DEFAULT '',started_at TEXT NOT NULL,finished_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS review_attempt ON promotion_reviews(attempt);
`

// No verifier output or free-form errors here: the summary may be exported.
type Review struct {
	Attempt  string `json:"attempt"`
	Source   string `json:"source"`
	Outcome  string `json:"outcome"`
	Stage    string `json:"stage,omitempty"`
	Started  string `json:"started_at"`
	Finished string `json:"finished_at,omitempty"`
}

func (s *Store) StartReview(ctx context.Context, attempt, source string) (int64, error) {
	res, err := s.db.ExecContext(ctx, "INSERT INTO promotion_reviews(attempt,source,started_at) VALUES(?,?,?)", attempt, source, now())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) RejectReview(ctx context.Context, id int64, stage string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE promotion_reviews SET outcome='rejected',stage=?,finished_at=? WHERE id=? AND outcome='pending'", stage, now(), id)
	return err
}

func approve(ctx context.Context, tx *sql.Tx, id int64, attempt string) error {
	res, err := tx.ExecContext(ctx, "UPDATE promotion_reviews SET outcome='accepted',finished_at=? WHERE id=? AND attempt=? AND outcome='pending'", now(), id, attempt)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return fmt.Errorf("invalid promotion review %d", id)
	}
	return nil
}

type reviewReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (s *Store) RunReviews(ctx context.Context, id string) ([]Review, error) {
	return reviews(ctx, s.db, "a.run_id=?", id)
}
func reviews(ctx context.Context, db reviewReader, filter, value string) ([]Review, error) {
	rows, err := db.QueryContext(ctx, `SELECT r.attempt,r.source,r.outcome,r.stage,r.started_at,r.finished_at
 FROM promotion_reviews r JOIN experiment_attempts a ON a.id=r.attempt WHERE `+filter+" ORDER BY r.id", value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Review
	for rows.Next() {
		var r Review
		if err := rows.Scan(&r.Attempt, &r.Source, &r.Outcome, &r.Stage, &r.Started, &r.Finished); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
