package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
)

func (e *Engine) admit(ctx context.Context, fl *config.Flow, c *Context) error {
	l := fl.Limits
	if len(l.ObjectiveFields) == 0 {
		return nil
	}
	// Hash structured values rather than interpolating a shell/template key.
	scope := fl.Name
	if l.ObjectiveGroup != "" {
		scope = "group:" + l.ObjectiveGroup
	}
	key := []any{scope, l.ObjectiveFields}
	for _, field := range l.ObjectiveFields {
		value := c.Event[field]
		switch v := value.(type) {
		case string:
			if strings.TrimSpace(v) == "" {
				return fmt.Errorf("empty objective field %q", field)
			}
		case float64, int, int64, json.Number:
		default:
			return fmt.Errorf("missing or non-scalar objective field %q", field)
		}
		key = append(key, value)
	}
	data, err := json.Marshal(key)
	if err != nil {
		return err
	}
	return e.Store.Admit(ctx, c.RunID, store.Budget{Objective: digest(data), MaxRuns: l.MaxObjectiveRuns, MaxCost: l.MaxObjectiveCost, Reserve: l.ReserveUSD})
}
