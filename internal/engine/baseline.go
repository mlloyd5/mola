package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/workspace"
)

func stepTimeout(st *config.Step) time.Duration {
	if d := st.Timeout.D(); d > 0 {
		return d
	}
	return defaultStepTimeout
}

// Serialize controlled measurements across processes sharing the lock path.
// An OS file lock is released on crash and never blocks the SQLite writer.
func (e *Engine) measure(ctx context.Context, src workspace.Source, st *config.Step, id string, patch []byte) (float64, error) {
	path := e.Project.Settings.MeasurementLock
	if path == "" {
		path = filepath.Join(e.Project.Settings.StateDir, "measure.lock")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	lockCtx, cancel := context.WithTimeout(ctx, stepTimeout(st))
	defer cancel()
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return 0, err
		}
		select {
		case <-lockCtx.Done():
			return 0, fmt.Errorf("measurement lock: %w", lockCtx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	x, err := e.Store.Experiment(ctx, st.Parallel.Experiment)
	if err != nil {
		return 0, err
	}
	if _, err := e.experimentStep(x); err != nil {
		return 0, err
	}
	if id == "" && x.SeedScore != nil {
		return *x.SeedScore, nil
	}
	samples := make([]float64, 3)
	for i := range samples {
		out, err := src.Replay(ctx, patch, "measure", st.Parallel.Score, stepTimeout(st))
		if err != nil {
			return 0, err
		}
		samples[i], err = parseScore(out)
		if err != nil {
			return 0, fmt.Errorf("measure: %w", err)
		}
	}
	if _, err := e.experimentStep(x); err != nil {
		return 0, err
	}
	ordered := slices.Clone(samples)
	slices.Sort(ordered)
	return e.Store.SaveMeasurement(ctx, st.Parallel.Experiment, id, ordered[1], samples)
}

func (e *Engine) experimentStep(x store.Experiment) (*config.Step, error) {
	fl := e.Project.Flows[x.Flow]
	if fl == nil || fl.Step(x.Step) == nil || fl.Step(x.Step).Parallel == nil {
		return nil, fmt.Errorf("experiment step %s/%s no longer exists", x.Flow, x.Step)
	}
	st := fl.Step(x.Step)
	pa := st.Parallel
	fingerprint, err := e.evaluatorHash(pa)
	if err != nil {
		return nil, err
	}
	if pa.Experiment != x.Name || fingerprint != x.EvaluatorSHA256 || pa.Minimize != x.Minimize {
		return nil, fmt.Errorf("experiment definition changed")
	}
	return st, nil
}

// Rollback is a new decision, not deletion of evidence or a Git reset.
func (e *Engine) Rollback(ctx context.Context, name, target string) error {
	x, err := e.Store.Experiment(ctx, name)
	if err != nil {
		return err
	}
	st, err := e.experimentStep(x)
	if err != nil {
		return err
	}
	var patch []byte
	var path, sha string
	if target == "seed" {
		target = ""
	} else {
		cs, err := e.Store.ExperimentCandidates(ctx, name)
		if err != nil {
			return err
		}
		for _, c := range cs {
			if c.Attempt == target && c.PromotedAt != "" {
				path, sha = c.Patch, c.PatchSHA256
				patch, err = workspace.ReadPatch(path, sha)
				if err != nil {
					return err
				}
				break
			}
		}
		if len(patch) == 0 {
			return fmt.Errorf("expected seed or a previously promoted attempt of %s", name)
		}
	}
	src := workspace.Source{Repo: x.Repo, Prefix: x.Prefix, Commit: x.Base, EvaluationFiles: st.Parallel.EvaluationFiles, Secrets: e.Store.Secrets}
	if err = src.Verify(ctx, patch, st.Parallel.Verify, stepTimeout(st)); err != nil {
		return fmt.Errorf("%s stays as it is, because %s can't be verified: %w", name, cmp.Or(target, "its seed"), err)
	}
	if path != "" {
		if _, err = workspace.ReadPatch(path, sha); err != nil {
			return err
		}
	}
	if _, err := e.experimentStep(x); err != nil {
		return err
	}
	return e.Store.Rollback(ctx, x, target)
}

// Run success is durable before a separate, optional promotion decision.
// Only consider the last visit of a step; never fall back to an older winner.
func (e *Engine) autoPromote(ctx context.Context, fl *config.Flow, rs *runState) {
	for _, st := range fl.Steps {
		if st.Parallel == nil || !st.Parallel.AutoPromote {
			continue
		}
		state := rs.ctx.Steps[st.ID]
		if state == nil {
			continue
		}
		c, err := e.promote(ctx, rs.ctx.RunID, state.Seq, "auto")
		if err != nil {
			e.Log.Warn("baseline not promoted", "run", rs.ctx.RunID, "step", st.ID, "err", err)
			continue
		}
		e.Log.Info("baseline promoted", "experiment", c.Experiment, "attempt", c.Attempt, "score", *c.Score)
	}
}
