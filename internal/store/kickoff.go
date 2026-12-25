package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// issueOf reads the ticket from a saved event in SQL. The event can be a
// redaction marker, so it is checked first.
func issueOf(column string) string {
	return "CASE WHEN json_valid(" + column + ") THEN json_extract(" + column + ",'$.issue') END"
}

// Working returns the delivery that keeps flow from claiming another, or nil.
// It has no run yet while it is only claimed. One whose worker stopped renewing
// its claim holds nothing up: the next Claim moves it aside.
func (s *Store) Working(ctx context.Context, flow string) (*Delivery, error) {
	var d Delivery
	err := s.db.QueryRowContext(ctx, `SELECT id,flow,event_id,state,attempts,run_id FROM inbox
 WHERE flow=? AND state IN ('claimed','running') AND deadline>? ORDER BY id LIMIT 1`, flow, time.Now().Unix()).
		Scan(&d.ID, &d.Flow, &d.EventID, &d.State, &d.Attempts, &d.RunID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// PreviousRun is the newest finished run whose event names ticket, or "".
// Runs of except, the council's flow, don't count: they only judge it.
func (s *Store) PreviousRun(ctx context.Context, ticket, except string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM runs WHERE status!='running' AND flow!=? AND `+issueOf("event")+`=?
 ORDER BY started_at DESC LIMIT 1`, except, ticket).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}
