package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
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

// What a run has merged on origin has to get into the project's checkout too.
const mergedMigration = `
ALTER TABLE acceptances ADD COLUMN merged TEXT NOT NULL DEFAULT '';
ALTER TABLE acceptances ADD COLUMN base TEXT NOT NULL DEFAULT '';
`

// States of an Acceptance.
const (
	AcceptancePending = "pending"
	AcceptanceDone    = "done" // the ticket was closed or advanced
	AcceptanceLeft    = "left" // to the operator, for the reason
)

type Acceptance struct {
	RunID       string `json:"run_id"`
	Ticket      string `json:"ticket"` // "" for work without one that Mola merged
	Commit      string `json:"commit"`
	ProjectHead string `json:"project_head"` // the project's commit when the run ended
	Reviewed    bool   `json:"reviewed"`
	Merged      string `json:"merged,omitempty"` // the merge commit, if Mola pushed one to origin
	Base        string `json:"base,omitempty"`   // the branch that it is on
	State       string `json:"state"`
	Reason      string `json:"reason,omitempty"` // of a pending one: why the checkout can't have the merge yet
	At          string `json:"at"`
	SettledAt   string `json:"settled_at,omitempty"`
}

// Older reports whether the work was accepted longer ago than d.
func (a Acceptance) Older(d time.Duration) bool {
	at, err := time.Parse(ts, a.At)
	return err == nil && time.Since(at) > d
}

// ExpectMerge saves an acceptance just before its merge is pushed. If Mola ends
// before the run does, this is all that is known about the push. Finalize puts
// the final one in its place.
func (s *Store) ExpectMerge(ctx context.Context, a Acceptance) error {
	return addAcceptance(ctx, s.db, a)
}

// ForgetMerge is for a push that origin refused.
func (s *Store) ForgetMerge(ctx context.Context, run string) error {
	return forgetMerge(ctx, s.db, run)
}

type execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func forgetMerge(ctx context.Context, db execer, run string) error {
	_, err := db.ExecContext(ctx, "DELETE FROM acceptances WHERE run_id=?", run)
	return err
}

func addAcceptance(ctx context.Context, db execer, a Acceptance) error {
	_, err := db.ExecContext(ctx, "INSERT INTO acceptances(run_id,ticket,head,project_head,reviewed,merged,base,at) VALUES(?,?,?,?,?,?,?,?)",
		a.RunID, a.Ticket, a.Commit, a.ProjectHead, a.Reviewed, a.Merged, a.Base, now())
	return err
}

const acceptanceColumns = "SELECT run_id,ticket,head,project_head,reviewed,merged,base,state,reason,at,settled_at FROM acceptances "

func scanAcceptance(row interface{ Scan(...any) error }) (a Acceptance, err error) {
	err = row.Scan(&a.RunID, &a.Ticket, &a.Commit, &a.ProjectHead, &a.Reviewed, &a.Merged, &a.Base, &a.State, &a.Reason, &a.At, &a.SettledAt)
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

// PendingAcceptances lists those of runs that have ended which wait, the oldest
// first.
func (s *Store) PendingAcceptances(ctx context.Context) ([]Acceptance, error) {
	rows, err := s.db.QueryContext(ctx, acceptanceColumns+`WHERE state='pending'
 AND NOT EXISTS(SELECT 1 FROM runs WHERE id=run_id AND status='running') ORDER BY at,run_id`)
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

// HoldAcceptance notes why the project's checkout can't have the merge of a
// pending one yet, or "" once nothing is in the way.
func (s *Store) HoldAcceptance(ctx context.Context, run, reason string) error {
	reason = s.reviewText(reason, maxBody)
	_, err := s.db.ExecContext(ctx, "UPDATE acceptances SET reason=? WHERE run_id=? AND state='pending' AND reason<>?", reason, run, reason)
	return err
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
