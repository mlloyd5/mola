package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// A row is what the council has said about one version of a ticket's text,
// under the key ticket.CouncilKey gives it. A verdict holds only the fields
// the council agreed on; an empty one means it agreed on nothing.
//
// status is pending (never finished a run), judged or failed. A failed row
// is never a verdict: retry_at is when to run the council again, or 0 to wait
// for the operator. claim marks a run in progress until claimed_until, so
// serve and mola triage don't both pay for one. Times are Unix seconds.
const councilSchema = `
CREATE TABLE IF NOT EXISTS council_verdicts(
	key TEXT PRIMARY KEY,
	ticket TEXT NOT NULL,
	status TEXT NOT NULL DEFAULT 'pending',
	verdict TEXT NOT NULL DEFAULT '{}',
	run_id TEXT NOT NULL DEFAULT '',
	error TEXT NOT NULL DEFAULT '',
	attempts INTEGER NOT NULL DEFAULT 0,
	retry_at INTEGER NOT NULL DEFAULT 0,
	claim TEXT NOT NULL DEFAULT '',
	claimed_until INTEGER NOT NULL DEFAULT 0,
	updated_at TEXT NOT NULL
);
`

// CouncilRecord is what is stored about one version of a ticket.
type CouncilRecord struct {
	Verdict  map[string]string // nil until judged
	RunID    string            // the last finished run
	Error    string            // why the last run gave no verdict; "" if it did
	Attempts int               // runs since the text was first seen that gave none
	RetryAt  time.Time         // zero: not until the operator asks
	Judging  bool              // a run is in progress
}

// CouncilWhen is which tickets a council run may be started for. None allows
// one that is being judged already.
type CouncilWhen int

const (
	CouncilDue   CouncilWhen = iota // not judged, and any wait after a failure is over
	CouncilNow                      // not judged, failures included
	CouncilAgain                    // any, judged included
)

// ErrCouncilClaim reports that another process took over the ticket, which
// it does once this one hasn't renewed its claim for a while.
var ErrCouncilClaim = errors.New("another council run took over this ticket")

// Council reads what is stored under key; ok is false if nothing is.
func (s *Store) Council(ctx context.Context, key string) (r CouncilRecord, ok bool, err error) {
	var status, verdict string
	var retry, until int64
	err = s.db.QueryRowContext(ctx, `SELECT status, verdict, run_id, error, attempts, retry_at, claimed_until
		FROM council_verdicts WHERE key = ?`, key).Scan(&status, &verdict, &r.RunID, &r.Error, &r.Attempts, &retry, &until)
	if errors.Is(err, sql.ErrNoRows) {
		return CouncilRecord{}, false, nil
	}
	if err != nil {
		return CouncilRecord{}, false, err
	}
	if retry > 0 {
		r.RetryAt = time.Unix(retry, 0)
	}
	r.Judging = until > time.Now().Unix()
	if status == "judged" {
		r.Verdict = map[string]string{}
		err = json.Unmarshal([]byte(verdict), &r.Verdict)
	}
	return r, true, err
}

// ClaimCouncil marks key as being judged under claim, a new random name, if
// when allows it. attempts is how many runs have failed so far.
func (s *Store) ClaimCouncil(ctx context.Context, key, ticket, claim string, when CouncilWhen) (attempts int, ok bool, err error) {
	at := time.Now()
	err = s.db.QueryRowContext(ctx, `INSERT INTO council_verdicts(key, ticket, claim, claimed_until, updated_at) VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET claim = excluded.claim, claimed_until = excluded.claimed_until, updated_at = excluded.updated_at
		WHERE claimed_until <= ? AND (status = 'pending' OR ? >= 2 OR status = 'failed' AND (? >= 1 OR retry_at BETWEEN 1 AND ?))
		RETURNING attempts`,
		key, ticket, claim, at.Add(lease).Unix(), now(), at.Unix(), when, when, at.Unix()).Scan(&attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return attempts, err == nil, err
}

// RenewCouncil keeps a claim. Call it every HeartbeatInterval while the
// council runs.
func (s *Store) RenewCouncil(ctx context.Context, key, claim string) error {
	return s.updateCouncil(ctx, key, claim, `claimed_until = ?`, time.Now().Add(lease).Unix())
}

// SaveVerdict records the verdict of the run that holds claim, and ends it.
func (s *Store) SaveVerdict(ctx context.Context, key, claim, runID string, verdict map[string]string) error {
	b, err := json.Marshal(verdict)
	if err != nil {
		return err
	}
	if verdict == nil {
		return fmt.Errorf("no verdict to save")
	}
	return s.updateCouncil(ctx, key, claim, `status = 'judged', verdict = ?, run_id = ?, error = '', attempts = 0,
		retry_at = 0, claim = '', claimed_until = 0`, string(b), runID)
}

// FailCouncil records that the run that holds claim gave no verdict, and ends
// the claim. A zero retry waits for the operator. An earlier verdict stands.
func (s *Store) FailCouncil(ctx context.Context, key, claim, runID, reason string, retry time.Time) error {
	at := int64(0)
	if !retry.IsZero() {
		at = retry.Unix()
	}
	return s.updateCouncil(ctx, key, claim, `
		run_id = iif(status = 'judged', run_id, ?), error = iif(status = 'judged', error, ?),
		attempts = iif(status = 'judged', attempts, attempts + 1), retry_at = iif(status = 'judged', 0, ?),
		status = iif(status = 'judged', status, 'failed'), claim = '', claimed_until = 0`, runID, reason, at)
}

// ReleaseCouncil ends a claim whose run was interrupted without counting a
// failed attempt. The run still counts toward its flow's max_objective_runs.
func (s *Store) ReleaseCouncil(ctx context.Context, key, claim string) error {
	return s.updateCouncil(ctx, key, claim, `claim = '', claimed_until = 0`)
}

func (s *Store) updateCouncil(ctx context.Context, key, claim, set string, args ...any) error {
	res, err := s.db.ExecContext(ctx, `UPDATE council_verdicts SET `+set+`, updated_at = ? WHERE key = ? AND claim = ?`,
		append(args, now(), key, claim)...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrCouncilClaim
	}
	return nil
}
