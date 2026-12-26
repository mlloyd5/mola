package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
)

func (e *Engine) admit(ctx context.Context, fl *config.Flow, runID string, data map[string]any) error {
	policy, err := objective(fl, data)
	if err != nil || policy.Objective == "" {
		return err
	}
	return e.Store.Admit(ctx, runID, policy)
}

// Refusal returns the store.ErrBudget that would stop one more run of fl for an
// event with this data, or nil.
func Refusal(ctx context.Context, st *store.Store, fl *config.Flow, data map[string]any) error {
	policy, err := objective(fl, data)
	if err != nil || policy.Objective == "" {
		return err
	}
	return st.Refusal(ctx, policy)
}

// objective is what fl's limits count for an event. It is empty for a flow that
// counts nothing.
func objective(fl *config.Flow, data map[string]any) (store.Budget, error) {
	l := fl.Limits
	if len(l.ObjectiveFields) == 0 {
		return store.Budget{}, nil
	}
	// Hash structured values rather than interpolating a shell/template key.
	scope := fl.Name
	if l.ObjectiveGroup != "" {
		scope = "group:" + l.ObjectiveGroup
	}
	key := []any{scope, l.ObjectiveFields}
	for _, field := range l.ObjectiveFields {
		value := data[field]
		switch v := value.(type) {
		case string:
			if strings.TrimSpace(v) == "" {
				return store.Budget{}, fmt.Errorf("empty objective field %q", field)
			}
		case float64, int, int64, json.Number:
		default:
			return store.Budget{}, fmt.Errorf("missing or non-scalar objective field %q", field)
		}
		key = append(key, value)
	}
	text, err := json.Marshal(key)
	if err != nil {
		return store.Budget{}, err
	}
	return store.Budget{Objective: digest(text), MaxRuns: l.MaxObjectiveRuns, MaxCost: l.MaxObjectiveCost, Reserve: l.ReserveUSD}, nil
}
