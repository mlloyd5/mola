package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// The council judges each ticket revision once. A verdict holds only the
// fields the council agreed on; an empty one means it agreed on nothing.
const councilSchema = `
CREATE TABLE IF NOT EXISTS council_verdicts(
	event_id TEXT PRIMARY KEY,
	ticket TEXT NOT NULL,
	run_id TEXT NOT NULL,
	verdict TEXT NOT NULL,
	judged_at TEXT NOT NULL
);
`

// Verdict returns the council's verdict on a ticket revision; ok is false if
// the council hasn't judged it.
func (s *Store) Verdict(ctx context.Context, eventID string) (verdict map[string]string, ok bool, err error) {
	var raw string
	err = s.db.QueryRowContext(ctx, `SELECT verdict FROM council_verdicts WHERE event_id = ?`, eventID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	verdict = map[string]string{}
	if err := json.Unmarshal([]byte(raw), &verdict); err != nil {
		return nil, false, err
	}
	return verdict, true, nil
}

// SaveVerdict records the council's verdict on a ticket revision, replacing
// an earlier one.
func (s *Store) SaveVerdict(ctx context.Context, eventID, ticket, runID string, verdict map[string]string) error {
	if verdict == nil {
		verdict = map[string]string{}
	}
	b, err := json.Marshal(verdict)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT OR REPLACE INTO council_verdicts(event_id, ticket, run_id, verdict, judged_at) VALUES (?, ?, ?, ?, ?)`,
		eventID, ticket, runID, string(b), now())
	return err
}
