package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// capMigration adds what a call may cost until its price is known. The index is
// for the calls of one day.
const capMigration = `
ALTER TABLE invocations ADD COLUMN reserve_usd REAL NOT NULL DEFAULT 0;
CREATE INDEX invocations_started ON invocations(started_at);
`

// ErrDailyCap is what every CapError is.
var ErrDailyCap = errors.New("daily cap")

// CapError refuses a call for which today's money doesn't last.
type CapError struct {
	Cap     float64
	Counted float64 // of today's calls
	Need    float64
}

func (e *CapError) Error() string {
	return fmt.Sprintf("%v: $%.2f of $%.2f is spent or reserved today, and the next work may need $%.2f", ErrDailyCap, e.Counted, e.Cap, e.Need)
}

func (e *CapError) Unwrap() error { return ErrDailyCap }

// HitDailyCap reports whether the daily cap ended the run.
func (r *Run) HitDailyCap() bool {
	return r.Status == StatusLimit && strings.HasPrefix(r.Error, ErrDailyCap.Error()+":")
}

// Spending is what one day's calls have used of the cap.
type Spending struct {
	Known    float64 `json:"spent_usd"`    // as reported or estimated
	Reserved float64 `json:"reserved_usd"` // for calls that run, or whose cost is unknown or estimated
}

// Counted is what the cap is compared with.
func (s Spending) Counted() float64 { return s.Known + s.Reserved }

// Allow returns a CapError if there is no room under cap for need more.
func (s Spending) Allow(cap, need float64) error {
	if need > 0 && s.Counted()+need > cap+1e-9 {
		return &CapError{cap, s.Counted(), need}
	}
	return nil
}

// ReserveDays is how long a dear call raises what its agent reserves.
const ReserveDays = 30

// reserveSQL is what a call may cost: the agent's own limit or, without one, its
// dearest call of the last ReserveDays. It is at least $1 and at most the cap: a
// cap below it would stop everything for ever. Its arguments are those of
// reserveArgs.
const reserveSQL = `CASE WHEN ? THEN 0.0 ELSE min(?, max(1.0, CASE WHEN ?>0 THEN ? ELSE
 (SELECT coalesce(max(cost_usd),0) FROM invocations WHERE agent=? AND cost_known=1 AND started_at>=?) END)) END`

func (i Invocation) reserveArgs() []any {
	most := i.Cap
	if most == 0 {
		most = math.MaxFloat64
	}
	return []any{i.Free, most, i.Limit, i.Limit, i.Agent, dayStart(time.Now().AddDate(0, 0, -ReserveDays))}
}

// checkCap refuses a call that was just written if it is one too many for the
// day.
func (i Invocation) checkCap(ctx context.Context, tx budgetReader, now time.Time) error {
	var own float64
	if err := tx.QueryRowContext(ctx, "SELECT reserve_usd FROM invocations WHERE run_id=? AND seq=? AND branch_index=?", i.RunID, i.Seq, i.Branch).Scan(&own); err != nil {
		return err
	}
	s, err := readSpending(ctx, tx, now)
	if err != nil {
		return err
	}
	s.Reserved -= own
	return s.Allow(i.Cap, own)
}

// Reserve returns what would be reserved for a call.
func (s *Store) Reserve(ctx context.Context, i Invocation) (usd float64, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT "+reserveSQL, i.reserveArgs()...).Scan(&usd)
	return usd, err
}

// Today adds up the calls that started today, by the local calendar.
func (s *Store) Today(ctx context.Context) (Spending, error) {
	return readSpending(ctx, s.db, time.Now())
}

// readSpending counts the calls of now's day. A call counts with its cost once
// that is known. Until then, and if it never is, it counts with what was
// reserved for it, or with $1 if an older Mola recorded it. A CLI may also say 0
// for a model that it has no price for: that isn't known if there are tokens.
// An estimate goes by the prices in mola.yaml, which must not get a project
// around its owner's cap: it counts as at least $1, like a call without a price.
func readSpending(ctx context.Context, db budgetReader, now time.Time) (Spending, error) {
	var s Spending
	var counted float64
	err := db.QueryRowContext(ctx, `SELECT coalesce(sum(cost_usd),0), coalesce(sum(
 CASE WHEN outcome!='running' AND cost_known=1 AND input_tokens+output_tokens+cache_read=0 THEN cost_usd
 WHEN outcome!='running' AND cost_known=1 AND cost_estimated=1 THEN max(cost_usd, CASE WHEN reserve_usd>0 THEN min(reserve_usd,1) ELSE 1 END)
 WHEN outcome!='running' AND cost_known=1 AND cost_usd>0 THEN cost_usd
 ELSE max(cost_usd, CASE WHEN reserve_usd>0 THEN reserve_usd WHEN harness='echo' THEN 0 ELSE 1 END) END),0)
 FROM invocations WHERE started_at>=?`, dayStart(now)).Scan(&s.Known, &counted)
	s.Reserved = counted - s.Known
	return s, err
}

// dayStart is the start of now's calendar day in its own time zone, to compare
// with started_at. That is written in UTC and without trailing zeros, so
// "...:00Z" sorts after "...:00.5Z", but both sort after "...:00".
func dayStart(now time.Time) string {
	y, m, d := now.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, now.Location()).UTC().Format("2006-01-02T15:04:05")
}
