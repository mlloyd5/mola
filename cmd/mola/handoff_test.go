package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
)

func TestHandoffExcludesRawContent(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(filepath.Join(t.TempDir(), "db"))
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(err)
	defer db.Close()
	e := &engine.Engine{Project: &config.Project{}, Store: db}
	r := &store.Run{ID: "r", Flow: "ask", Event: "secret", StartedAt: time.Now(), Status: store.StatusRunning}
	check(db.CreateRun(ctx, r))
	check(db.Admit(ctx, "r", store.Budget{Objective: "abc", MaxCost: 5, Reserve: 1}))
	check(db.AddStep(ctx, &store.StepRecord{RunID: "r", Seq: 1, Step: "a", Output: "secret"}, store.Candidate{Output: "secret", Error: "secret", Agent: "pi", PatchSHA256: "patch"}))
	r.Status = store.StatusFailed
	r.FinishedAt = &r.StartedAt
	check(db.FinishRun(ctx, r))
	var out bytes.Buffer
	check(writeHandoff(ctx, e, "r", &out))
	if !json.Valid(out.Bytes()) || strings.Contains(out.String(), "secret") || !strings.Contains(out.String(), `"remaining_usd":5`) || !strings.Contains(out.String(), `"failed":true`) {
		t.Fatal(out.String())
	}
}
