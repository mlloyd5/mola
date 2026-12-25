package store

import (
	"context"
	"errors"
	"time"
)

// hookMigration adds the results of hooks around agent calls. branch is as in
// invocations. exit is -1 if the hook didn't exit by itself.
const hookMigration = `
CREATE TABLE hook_results(
 run_id TEXT NOT NULL, seq INTEGER NOT NULL, branch INTEGER NOT NULL,
 on_ TEXT NOT NULL, name TEXT NOT NULL, check_name TEXT NOT NULL, level TEXT NOT NULL,
 step TEXT NOT NULL, attempt INTEGER NOT NULL,
 status TEXT NOT NULL DEFAULT 'running', exit INTEGER NOT NULL DEFAULT -1, reason TEXT NOT NULL DEFAULT '',
 started TEXT NOT NULL, finished TEXT NOT NULL DEFAULT '',
 PRIMARY KEY(run_id,seq,branch,on_,name)
);
CREATE TRIGGER reconcile_hooks AFTER UPDATE OF status ON runs
WHEN NEW.status!='running'
BEGIN
 UPDATE hook_results SET status='interrupted',finished=NEW.finished_at WHERE run_id=NEW.id AND status='running';
END;
`

// Hook statuses. One whose worker disappeared is 'interrupted'.
const (
	HookPass      = "pass"
	HookRefused   = "refused"   // it said no
	HookBroken    = "broken"    // it couldn't say
	HookCancelled = "cancelled" // Mola stopped it because the run ended
)

// HookResult is one hook that ran before or after an agent call.
type HookResult struct {
	RunID    string `json:"run_id"`
	Seq      int    `json:"seq"`
	Branch   int    `json:"branch"`
	Step     string `json:"step"`
	On       string `json:"on"`
	Name     string `json:"name"`
	Check    string `json:"check,omitempty"`
	Level    string `json:"level"`   // project | step
	Attempt  int    `json:"attempt"` // of the step, 1 unless a hook refused the one before
	Status   string `json:"status"`
	Exit     int    `json:"exit"`
	Reason   string `json:"reason,omitempty"`
	Started  string `json:"started_at"`
	Finished string `json:"finished_at,omitempty"`
}

// StartHook records a hook that is about to run. Like an agent call, it can't
// start once the run is over or its delivery was given back.
func (s *Store) StartHook(ctx context.Context, h HookResult) error {
	res, err := s.db.ExecContext(ctx, `INSERT INTO hook_results(run_id,seq,branch,on_,name,check_name,level,step,attempt,started)
 SELECT id,?,?,?,?,?,?,?,?,? FROM runs WHERE id=? AND status='running'
 AND NOT EXISTS(SELECT 1 FROM inbox WHERE run_id=runs.id AND state!='running')`,
		h.Seq, h.Branch, h.On, h.Name, s.Secrets.Redact(h.Check), h.Level, h.Step, h.Attempt, now(), h.RunID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return errors.New("run is no longer active")
	}
	return nil
}

func (s *Store) EndHook(ctx context.Context, h HookResult) error {
	_, err := s.db.ExecContext(ctx, `UPDATE hook_results SET status=?,exit=?,reason=?,finished=?
 WHERE run_id=? AND seq=? AND branch=? AND on_=? AND name=? AND status='running'`,
		h.Status, h.Exit, s.Secrets.Redact(h.Reason), now(), h.RunID, h.Seq, h.Branch, h.On, h.Name)
	return err
}

// HookResults lists a run's hooks in the order they started.
func (s *Store) HookResults(ctx context.Context, run string) ([]HookResult, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT run_id,seq,branch,step,on_,name,check_name,level,attempt,status,exit,reason,started,finished
 FROM hook_results WHERE run_id=? ORDER BY seq,rowid`, run)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HookResult{}
	for rows.Next() {
		var h HookResult
		if err := rows.Scan(&h.RunID, &h.Seq, &h.Branch, &h.Step, &h.On, &h.Name, &h.Check, &h.Level, &h.Attempt, &h.Status, &h.Exit, &h.Reason, &h.Started, &h.Finished); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (h HookResult) Duration(at time.Time) time.Duration { return elapsed(h.Started, h.Finished, at) }
