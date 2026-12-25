package store

import (
	"context"
	"time"
)

// pollMigration adds what stopped a flow's last poll by mola serve, whose log
// may be nowhere the operator looks. until is when it no longer says anything,
// since a serve that was killed can't take it back.
const pollMigration = `
CREATE TABLE poll_errors(flow TEXT PRIMARY KEY, error TEXT NOT NULL, at TEXT NOT NULL, until INTEGER NOT NULL);
`

// PollError is why mola serve can't run a flow.
type PollError struct {
	Error string
	At    time.Time // when it last failed
}

// PollFailed records that serve could not poll flow and tries again within
// every.
func (s *Store) PollFailed(ctx context.Context, flow, why string, every time.Duration) error {
	at := time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO poll_errors(flow,error,at,until) VALUES(?,?,?,?)`,
		flow, s.Secrets.Redact(why), at.Format(time.RFC3339Nano), at.Add(2*every+time.Minute).Unix())
	return err
}

// PollWorked records that flow was polled, or that serve ended.
func (s *Store) PollWorked(ctx context.Context, flow string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM poll_errors WHERE flow=?`, flow)
	return err
}

// PollErrors returns the flows that a running serve can't poll now.
func (s *Store) PollErrors(ctx context.Context) (map[string]PollError, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT flow,error,at FROM poll_errors WHERE until>?`, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]PollError{}
	for rows.Next() {
		var flow, at string
		var e PollError
		if err := rows.Scan(&flow, &e.Error, &at); err != nil {
			return nil, err
		}
		if e.At, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, err
		}
		out[flow] = e
	}
	return out, rows.Err()
}
