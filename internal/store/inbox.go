package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mlloyd5/mola/internal/event"
)

const inboxSchema = `
CREATE TABLE IF NOT EXISTS inbox(
 id INTEGER PRIMARY KEY, flow TEXT NOT NULL, event_id TEXT NOT NULL, payload TEXT NOT NULL,
 state TEXT NOT NULL DEFAULT 'queued', attempts INTEGER NOT NULL DEFAULT 0, token TEXT NOT NULL DEFAULT '',
 run_id TEXT NOT NULL DEFAULT '', deadline INTEGER NOT NULL DEFAULT 0, UNIQUE(flow,event_id)
);
CREATE INDEX IF NOT EXISTS inbox_work ON inbox(flow,state,id);
CREATE UNIQUE INDEX IF NOT EXISTS inbox_owner ON inbox(token) WHERE token!='';
CREATE UNIQUE INDEX IF NOT EXISTS inbox_run ON inbox(run_id) WHERE run_id!='';
`

const lease = 6 * HeartbeatInterval

type Delivery struct {
	ID       int64  `json:"id"`
	Flow     string `json:"flow"`
	EventID  string `json:"event_id"`
	State    string `json:"state"`
	Attempts int    `json:"attempts"`
	RunID    string `json:"run_id,omitempty"`
}

type Claim struct {
	Event event.Event
	Token string
}

// Enqueue commits the poll as one unit. Take a write lock before checking the
// cursor so a slow concurrent poll cannot move it backwards.
func (s *Store) Enqueue(ctx context.Context, flow, previous, next string, events []event.Event) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO cursors VALUES(?,?,?)", flow, "", now()); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, "UPDATE cursors SET value=?,updated_at=? WHERE flow=? AND value=?", next, now(), flow, previous)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return errors.New("stale poll cursor; poll again")
	}
	for _, ev := range events {
		if ev.ID == "" {
			return errors.New("empty event ID")
		}
		if ev.Data == nil {
			ev.Data = map[string]any{}
		}
		payload, err := json.Marshal(ev.Data)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO seen VALUES(?,?,?)", flow, ev.ID, now())
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			continue
		}
		state := "queued"
		clean, ok := s.Secrets.RedactEvent(string(payload))
		if !ok {
			state = "quarantined"
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO inbox(flow,event_id,payload,state) VALUES(?,?,?,?)", flow, ev.ID, clean, state); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// No side effects are possible until CreateRun binds the token. Only these
// pre-start leases can be retried automatically. A started run needs review.
//
// With tickets, it takes only a delivery for one of them.
func (s *Store) Claim(ctx context.Context, flow string, tickets ...string) (*Claim, error) {
	only, err := json.Marshal(tickets)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	t := time.Now()
	_, err = tx.ExecContext(ctx, `UPDATE inbox SET state=CASE WHEN state='claimed' AND attempts<3 THEN 'queued' ELSE 'review' END,
 token='', deadline=0 WHERE flow=? AND state IN ('claimed','running') AND deadline<=?`, flow, t.Unix())
	if err != nil {
		return nil, err
	}
	// Older databases can contain a scalar redaction marker or a malformed
	// payload. Commit its quarantine with the next claim instead of rolling
	// back and retrying the same head of the queue forever.
	for {
		c := &Claim{Token: rand.Text()}
		var payload string
		err = tx.QueryRowContext(ctx, `UPDATE inbox SET state='claimed',token=?,deadline=?,attempts=attempts+1
 WHERE id=(SELECT id FROM inbox WHERE flow=? AND state='queued'
  AND (? OR `+issueOf("payload")+` IN (SELECT value FROM json_each(?))) ORDER BY id LIMIT 1)
 AND NOT EXISTS(SELECT 1 FROM inbox WHERE flow=? AND state IN ('claimed','running'))
 RETURNING event_id,payload`, c.Token, time.Now().Add(lease).Unix(), flow, len(tickets) == 0, string(only), flow).Scan(&c.Event.ID, &payload)
		if err == sql.ErrNoRows {
			return nil, tx.Commit()
		}
		if err != nil {
			return nil, err
		}
		clean, ok := s.Secrets.RedactEvent(payload)
		if ok && json.Unmarshal([]byte(clean), &c.Event.Data) == nil && c.Event.Data != nil {
			return c, tx.Commit()
		}
		if _, err = tx.ExecContext(ctx, "UPDATE inbox SET state='quarantined',token='',deadline=0 WHERE token=?", c.Token); err != nil {
			return nil, err
		}
	}
}

// Release returns a claim whose run never started. It either goes back to the
// queue without using up an attempt, or is dropped and forgotten, so that the
// trigger may offer the same event again later.
func (s *Store) Release(ctx context.Context, c *Claim, drop bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var flow string
	const held = " WHERE token=? AND state='claimed' RETURNING flow"
	if drop {
		err = tx.QueryRowContext(ctx, "DELETE FROM inbox"+held, c.Token).Scan(&flow)
	} else {
		err = tx.QueryRowContext(ctx, "UPDATE inbox SET state='queued',token='',deadline=0,attempts=attempts-1"+held, c.Token).Scan(&flow)
	}
	if err == sql.ErrNoRows {
		return errors.New("delivery lease lost before start")
	}
	if err != nil {
		return err
	}
	if drop {
		if _, err = tx.ExecContext(ctx, "DELETE FROM seen WHERE flow=? AND event_id=?", flow, c.Event.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Delivery finds an event's delivery in any state, or nil if it was never queued.
func (s *Store) Delivery(ctx context.Context, flow, eventID string) (*Delivery, error) {
	var d Delivery
	err := s.db.QueryRowContext(ctx, "SELECT id,flow,event_id,state,attempts,run_id FROM inbox WHERE flow=? AND event_id=?", flow, eventID).
		Scan(&d.ID, &d.Flow, &d.EventID, &d.State, &d.Attempts, &d.RunID)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// EventIDs lists the event IDs of every delivery, in any flow and state.
func (s *Store) EventIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT DISTINCT event_id FROM inbox ORDER BY event_id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Inbox omits payloads and ownership tokens. Completed items remain deduplicated.
func (s *Store) Inbox(ctx context.Context) ([]Delivery, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,flow,event_id,state,attempts,run_id FROM inbox WHERE state!='done' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Delivery{}
	for rows.Next() {
		var item Delivery
		if err = rows.Scan(&item.ID, &item.Flow, &item.EventID, &item.State, &item.Attempts, &item.RunID); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// Resolve is an operator assertion that the previous worker is stopped and
// any external effect was reconciled. Fence late finalization by the old run.
// A run whose lease has passed counts as awaiting review before the flow's next
// Claim says so: that may never come, and would start other work.
func (s *Store) Resolve(ctx context.Context, id int64, action string) error {
	state := "done"
	switch action {
	case "retry":
		state = "queued"
	case "ack":
	default:
		return fmt.Errorf("expected retry or ack")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var run string
	err = tx.QueryRowContext(ctx, `UPDATE inbox SET state=?,token='',deadline=0 WHERE id=?
 AND (state='review' OR (state='quarantined' AND ?='ack') OR (state='running' AND deadline<=?)) RETURNING run_id`, state, id, action, time.Now().Unix()).Scan(&run)
	if err == sql.ErrNoRows {
		return fmt.Errorf("delivery %d is not awaiting review or cannot be retried (quarantine permits ack only)", id)
	}
	if err != nil {
		return err
	}
	if run != "" {
		_, err = tx.ExecContext(ctx, "UPDATE runs SET status='failed',finished_at=?,error='interrupted; reconciled by operator' WHERE id=? AND status='running'", now(), run)
		if err != nil {
			return err
		}
		if state == "queued" {
			if _, err = tx.ExecContext(ctx, "UPDATE inbox SET run_id='' WHERE id=?", id); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}
