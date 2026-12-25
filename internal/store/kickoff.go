package store

import (
	"context"
	"database/sql"
	"encoding/json"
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
// Runs of except, the council's flow, don't count: they only judge it. Nor do
// holdout runs, which the run that gets this ID couldn't look at.
func (s *Store) PreviousRun(ctx context.Context, ticket, except string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM runs WHERE status!='running' AND flow!=? AND `+issueOf("event")+`=?
 AND NOT EXISTS(SELECT 1 FROM run_profiles WHERE run_id=runs.id AND holdout)
 ORDER BY started_at DESC LIMIT 1`, except, ticket).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// Worked returns those of tickets that a run was started for, however it ended,
// or that a worker has just taken. Runs of except, the council's flow, don't
// count.
func (s *Store) Worked(ctx context.Context, tickets []string, except string) ([]string, error) {
	these, err := json.Marshal(tickets)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT value FROM json_each(?)
 WHERE value IN (SELECT `+issueOf("event")+` FROM runs WHERE flow!=?)
 OR value IN (SELECT `+issueOf("payload")+` FROM inbox WHERE state='claimed' AND flow!=?)`, string(these), except, except)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// TicketRuns returns every run whose event names one of tickets, by ticket, the
// oldest first.
func (s *Store) TicketRuns(ctx context.Context, tickets []string) (map[string][]Run, error) {
	these, err := json.Marshal(tickets)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+runColumns+` FROM runs r
 WHERE `+issueOf("r.event")+` IN (SELECT value FROM json_each(?)) ORDER BY r.started_at,r.id`, string(these))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]Run{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		var ev struct{ Issue string }
		if err := json.Unmarshal([]byte(r.Event), &ev); err != nil {
			return nil, err
		}
		out[ev.Issue] = append(out[ev.Issue], *r)
	}
	return out, rows.Err()
}

// Interrupted reports whether an unfinished run's worker has stopped renewing
// its lease, so that only the operator can end the run: with Resolve on its
// delivery, or with ReconcileManual if that is 0.
func (s *Store) Interrupted(ctx context.Context, run string) (delivery int64, yes bool, err error) {
	t := time.Now()
	err = s.db.QueryRowContext(ctx, `SELECT coalesce(i.id,0), CASE
  WHEN i.id IS NOT NULL THEN i.state='review' OR i.state='running' AND i.deadline<=?
  ELSE unixepoch(r.started_at)<? AND NOT EXISTS(SELECT 1 FROM run_activity WHERE run_id=r.id AND heartbeat>=?) END
 FROM runs r LEFT JOIN inbox i ON i.run_id=r.id WHERE r.id=? AND r.status='running'`,
		t.Unix(), t.Add(-lease).Unix(), t.Add(-lease).Unix(), run).Scan(&delivery, &yes)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return delivery, yes, err
}
