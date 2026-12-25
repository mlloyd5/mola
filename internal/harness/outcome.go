package harness

// Outcome says how a call ended. It is saved with the call. A value this
// version doesn't know, written by a newer one, is shown as it is.
type Outcome string

const (
	OK          Outcome = "ok"
	Failed      Outcome = "error"
	LimitTurns  Outcome = "limit_turns"
	LimitCost   Outcome = "limit_cost"
	RateLimited Outcome = "rate_limited"
	Denied      Outcome = "denied" // the CLI ended the run because of a denial
	Auth        Outcome = "auth"
	Incomplete  Outcome = "incomplete" // cut off, or no answer in the requested form

	// These are Mola's own reasons, so no adapter returns them. The store adds
	// "interrupted" for a call whose worker disappeared.
	Violation Outcome = "violation"
	Timeout   Outcome = "timeout"
	Cancelled Outcome = "cancelled"
)
