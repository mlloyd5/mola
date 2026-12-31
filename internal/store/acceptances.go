package store

import (
	"context"
	"database/sql"
	"errors"
)

// An acceptance is work of a run that an accept step found good. It waits there
// until the project's own checkout has it, and the run's ticket follows then.
const acceptanceMigration = `
CREATE TABLE acceptances(
 run_id TEXT PRIMARY KEY,ticket TEXT NOT NULL,head TEXT NOT NULL,project_head TEXT NOT NULL,reviewed INTEGER NOT NULL,
 state TEXT NOT NULL DEFAULT 'pending',reason TEXT NOT NULL DEFAULT '',at TEXT NOT NULL,settled_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX acceptances_state ON acceptances(state,at);
ALTER TABLE review_reports ADD COLUMN base TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN outer_run TEXT NOT NULL DEFAULT '';
`

// States of an Acceptance.
const (
	AcceptancePending = "pending"
	AcceptanceDone    = "done" // the ticket was closed or advanced
	AcceptanceLeft    = "left" // to the operator, for the reason
)

type Acceptance struct {
	RunID       string `json:"run_id"`
	Ticket      string `json:"ticket"`
	Commit      string `json:"commit"`
	ProjectHead string `json:"project_head"` // the project's commit when the run ended
	Reviewed    bool   `json:"reviewed"`
	State       string `json:"state"`
	Reason      string `json:"reason,omitempty"`
	At          string `json:"at"`
	SettledAt   string `json:"settled_at,omitempty"`
}

func addAcceptance(ctx context.Context, tx *sql.Tx, a Acceptance) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO acceptances(run_id,ticket,head,project_head,reviewed,at) VALUES(?,?,?,?,?,?)",
		a.RunID, a.Ticket, a.Commit, a.ProjectHead, a.Reviewed, now())
	return err
}

const acceptanceColumns = "SELECT run_id,ticket,head,project_head,reviewed,state,reason,at,settled_at FROM acceptances "

func scanAcceptance(row interface{ Scan(...any) error }) (a Acceptance, err error) {
	err = row.Scan(&a.RunID, &a.Ticket, &a.Commit, &a.ProjectHead, &a.Reviewed, &a.State, &a.Reason, &a.At, &a.SettledAt)
	return a, err
}

// Acceptance returns what became of the work of a run, or nil if no accept step
// accepted it.
func (s *Store) Acceptance(ctx context.Context, run string) (*Acceptance, error) {
	a, err := scanAcceptance(s.db.QueryRowContext(ctx, acceptanceColumns+"WHERE run_id=?", run))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &a, err
}

// PendingAcceptances lists those that wait, the oldest first.
func (s *Store) PendingAcceptances(ctx context.Context) ([]Acceptance, error) {
	rows, err := s.db.QueryContext(ctx, acceptanceColumns+"WHERE state='pending' ORDER BY at,run_id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Acceptance
	for rows.Next() {
		a, err := scanAcceptance(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// SettleAcceptance ends a pending one as state. did is false if another process
// was faster.
func (s *Store) SettleAcceptance(ctx context.Context, run, state, reason string) (did bool, err error) {
	res, err := s.db.ExecContext(ctx, "UPDATE acceptances SET state=?,reason=?,settled_at=? WHERE run_id=? AND state='pending'",
		state, s.reviewText(reason, maxBody), now(), run)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// AcceptStep returns the last accept step of a run and its output. step is ""
// if none has ended.
func (s *Store) AcceptStep(ctx context.Context, run string) (seq int, step, output string, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT seq,step,output FROM steps WHERE run_id=? AND kind='accept' ORDER BY seq DESC LIMIT 1", run).Scan(&seq, &step, &output)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return seq, step, output, err
}
