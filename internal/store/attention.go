package store

import (
	"context"
	"time"
)

// Dismissals hide an item from the operator's attention list. They are not a
// decision: nothing else reads them and no evidence is removed.
const attentionSchema = `
CREATE TABLE IF NOT EXISTS dismissals(
 kind TEXT NOT NULL, id TEXT NOT NULL, created_at TEXT NOT NULL, PRIMARY KEY(kind,id)
);
`

// Kinds of item that can be dismissed.
const (
	DismissRun     = "run"
	DismissAttempt = "attempt"
)

func (s *Store) Dismiss(ctx context.Context, kind, id string) error {
	_, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO dismissals VALUES(?,?,?)", kind, id, now())
	return err
}

// Settle records that the operator has dealt with a ticket, so that nobody has
// to look any more at its runs that ended badly or at what they left in the
// inbox. run is the one that held the ticket, or "": its saved event can be a
// redaction marker. A run that hasn't ended stays, since its worker may still be
// at work.
func (s *Store) Settle(ctx context.Context, ticket, run string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ended := ` FROM runs WHERE status!='running' AND (id=? OR ` + issueOf("event") + `=?)`
	if _, err := tx.ExecContext(ctx, `UPDATE inbox SET state='done',token='',deadline=0 WHERE state='review' AND run_id IN (SELECT id`+ended+`)`, run, ticket); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO dismissals(kind,id,created_at) SELECT 'run',id,?`+ended+` AND status IN ('failed','limit')`, now(), run, ticket); err != nil {
		return err
	}
	return tx.Commit()
}

// Superseded reports whether run has ended and its flow has started another for
// the same ticket since, which then says how the ticket stands.
func (s *Store) Superseded(ctx context.Context, run string) (yes bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runs r JOIN runs n ON n.flow=r.flow AND n.started_at>r.started_at
 WHERE r.id=? AND r.status!='running' AND `+issueOf("n.event")+`=`+issueOf("r.event")+`)`, run).Scan(&yes)
	return yes, err
}

const reconciled = "interrupted; reconciled by operator"

// Failures lists runs since the given time that ended badly and still need a
// look, newest first. It leaves out runs that were dismissed or reconciled,
// those waiting in the inbox, those followed by any run for the same ticket, and
// those followed by a running or successful one for the same event or the next
// scheduled time. Runs that skip accepts, if it isn't nil, are left out too and
// don't use up limit.
func (s *Store) Failures(ctx context.Context, since time.Time, limit int, skip func(Run) bool) ([]Run, error) {
	// Saved events can be redaction markers, so check before reading the
	// ticket from them.
	rows, err := s.db.QueryContext(ctx, `SELECT `+runColumns+`
 FROM runs r WHERE r.status IN ('failed','limit') AND r.started_at>=? AND r.error!=?
 AND NOT EXISTS(SELECT 1 FROM dismissals d WHERE d.kind='run' AND d.id=r.id)
 AND NOT EXISTS(SELECT 1 FROM inbox i WHERE i.run_id=r.id AND i.state='review')
 AND NOT EXISTS(SELECT 1 FROM runs n WHERE n.flow=r.flow AND n.started_at>r.started_at
  AND (n.status IN ('running','succeeded') AND (n.event_id=r.event_id OR (n.event_id LIKE 'cron:%' AND r.event_id LIKE 'cron:%'))
   OR `+issueOf("n.event")+`=`+issueOf("r.event")+`))
 ORDER BY r.started_at DESC`, since.UTC().Format(ts), reconciled)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for len(out) < limit && rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		if skip == nil || !skip(*r) {
			out = append(out, *r)
		}
	}
	return out, rows.Err()
}

// Winners lists winning candidates that could still replace their
// experiment's current baseline, newest first. It leaves out those dismissed
// or already rejected by verification.
func (s *Store) Winners(ctx context.Context, limit int) ([]Candidate, error) {
	return s.candidates(ctx, `WHERE c.winner=1 AND c.error='' AND c.score IS NOT NULL AND p.path IS NOT NULL AND a.promoted_at=''
 AND a.parent=(SELECT accepted FROM experiments WHERE name=a.experiment)
 AND coalesce(g.generation,0)=coalesce((SELECT max(generation) FROM baseline_history WHERE experiment=a.experiment),0)
 AND (SELECT status FROM runs WHERE id=c.run_id)='succeeded'
 AND NOT EXISTS(SELECT 1 FROM promotion_reviews v WHERE v.attempt=a.id AND v.outcome='rejected')
 AND NOT EXISTS(SELECT 1 FROM dismissals d WHERE d.kind='attempt' AND d.id=a.id)
 ORDER BY a.rowid DESC LIMIT ?`, limit)
}
