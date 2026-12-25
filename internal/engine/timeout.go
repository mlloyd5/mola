package engine

import (
	"cmp"
	"time"

	"github.com/mlloyd5/mola/internal/config"
)

// StepTimeout is how long one visit to st may take when agent runs it, or no
// agent for a command: the step's own timeout, the agent's or the default.
func StepTimeout(st *config.Step, agent config.Agent) time.Duration {
	return cmp.Or(st.Timeout.D(), agent.Timeout.D(), defaultStepTimeout)
}
