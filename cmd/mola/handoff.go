package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
)

// A reference packet, not a transcript. No event data, free-form errors,
// credentials, shell commands, output text or patch bytes are copied.
type attemptRef struct {
	ID     string   `json:"id"`
	Parent string   `json:"parent,omitempty"`
	Agent  string   `json:"agent"`
	Failed bool     `json:"failed"`
	Winner bool     `json:"winner"`
	Score  *float64 `json:"score,omitempty"`
	Digest string   `json:"patch_sha256,omitempty"`
}
type handoff struct {
	Reviews     []store.Review              `json:"reviews,omitempty"`
	Constraints []string                    `json:"constraints,omitempty"`
	TaskClass   string                      `json:"task_class,omitempty"`
	Holdout     bool                        `json:"holdout"`
	Run         string                      `json:"run"`
	Flow        string                      `json:"flow"`
	Status      string                      `json:"status"`
	Objective   string                      `json:"objective,omitempty"`
	Budget      *store.Budget               `json:"budget,omitempty"`
	Remaining   *float64                    `json:"remaining_usd,omitempty"`
	Attempts    []attemptRef                `json:"attempts,omitempty"`
	Baselines   map[string]store.Experiment `json:"baselines,omitempty"`
}

func writeHandoff(ctx context.Context, e *engine.Engine, id string, w io.Writer) error {
	run, err := lookupRun(ctx, e.Store, id)
	if err != nil {
		return err
	}
	if run.Status == store.StatusRunning {
		return fmt.Errorf("wait for run completion")
	}
	h := handoff{Run: run.ID, Flow: run.Flow, Status: run.Status, Baselines: map[string]store.Experiment{}}
	h.Objective = run.Profile.Description
	h.Constraints, h.TaskClass, h.Holdout = run.Profile.Constraints, run.Profile.TaskClass, run.Profile.Holdout
	b, err := e.Store.Budget(ctx, run.ID)
	if err != nil {
		return err
	}
	if b.Objective != "" {
		h.Budget = &b
		if b.MaxCost > 0 && b.Unknown == 0 {
			left := max(0, b.MaxCost-b.Spent-b.Reserved)
			h.Remaining = &left
		}
	}
	h.Reviews, err = e.Store.RunReviews(ctx, run.ID)
	if err != nil {
		return err
	}
	rows, err := e.Store.RunCandidates(ctx, run.ID)
	if err != nil {
		return err
	}
	for _, c := range rows {
		ref := c.Attempt
		if ref == "" {
			ref = fmt.Sprintf("%s:%d:%d", run.ID, c.Seq, c.Index)
		}
		h.Attempts = append(h.Attempts, attemptRef{ID: ref, Parent: c.Parent, Agent: c.Agent, Failed: c.Error != "", Winner: c.Winner, Score: c.Score, Digest: c.PatchSHA256})
		if c.Experiment != "" {
			if _, ok := h.Baselines[c.Experiment]; !ok {
				x, err := e.Store.Experiment(ctx, c.Experiment)
				if err != nil {
					return err
				}
				x.Repo, x.Patch, x.Prefix = "", "", ""
				h.Baselines[c.Experiment] = x
			}
		}
	}
	return json.NewEncoder(w).Encode(map[string]any{"handoff": h})
}
