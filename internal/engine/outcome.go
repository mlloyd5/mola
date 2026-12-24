package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/mlloyd5/mola/internal/harness"
	"github.com/mlloyd5/mola/internal/proc"
)

// errStopped is why a run ended when the operator asked for it.
var errStopped = errors.New("stopped by operator")

// callOutcome says how a call ended and why. When Mola stopped the call, that
// is the answer, whatever the CLI printed on its way out. Otherwise the
// adapter knows best, and an adapter that doesn't say is judged by its error.
func callOutcome(ctx context.Context, r harness.Result, err error, timeout time.Duration) (harness.Outcome, string) {
	switch {
	case errors.Is(err, proc.ErrTimeout):
		return harness.Timeout, fmt.Sprintf("stopped at its %s timeout", timeout)
	case err != nil && ctx.Err() != nil && errors.Is(err, context.Cause(ctx)):
		why := context.Cause(ctx).Error()
		if errors.Is(context.Cause(ctx), context.Canceled) {
			why = "Mola was stopped: " + why // by a signal
		}
		return harness.Cancelled, why
	case err == nil && r.Outcome == "":
		return harness.OK, r.Detail
	case err == nil:
		return r.Outcome, r.Detail
	}
	if r.Outcome == "" || r.Outcome == harness.OK {
		r.Outcome = harness.Failed
	}
	if r.Detail == "" {
		r.Detail = err.Error()
	}
	return r.Outcome, r.Detail
}
