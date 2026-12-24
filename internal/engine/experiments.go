package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/workspace"
)

func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

// Only fingerprint explicitly declared benchmark inputs. Never enumerate
// the host environment or infer credentials from an agent's configuration.
func (e *Engine) evaluatorHash(pa *config.Parallel) (string, error) {
	parts := []string{pa.Score, pa.Verify}
	if pa.MeasureSeed || pa.EvaluationVersion != "" {
		parts = append(parts, fmt.Sprint(pa.MeasureSeed), pa.EvaluationVersion)
	}
	if pa.RequireSeparation || pa.MinImprovement != 0 || len(pa.EvaluationFiles) > 0 {
		parts = append(parts, fmt.Sprint(pa.RequireSeparation), fmt.Sprint(pa.MinImprovement))
		parts = append(parts, pa.EvaluationFiles...)
	}
	data, _ := json.Marshal(parts)
	if pa.Threshold != nil {
		data = append(data, fmt.Sprintf("threshold:%g", *pa.Threshold)...)
	}
	for _, name := range e.scoreRepos(pa.Score) {
		data = append(data, fmt.Sprintf("\x00repo %s\x00%s", name, e.Project.Repos[name].Path)...)
	}
	for _, input := range pa.EvaluationInputs {
		path := input
		if !filepath.IsAbs(path) {
			path = filepath.Join(e.Project.Dir, path)
		}
		info, err := os.Stat(path)
		if err != nil {
			return "", fmt.Errorf("evaluation input: %w", err)
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("evaluation input %q must be a regular file", input)
		}
		f, err := os.Open(path)
		if err != nil {
			return "", err
		}
		h := sha256.New()
		_, err = io.Copy(h, f)
		f.Close()
		if err != nil {
			return "", err
		}
		data = append(data, fmt.Sprintf("\x00%s\x00%x", input, h.Sum(nil))...)
	}
	return digest(data), nil
}

// scoreRepos lists the repos a score command names. A moved repo is a
// different benchmark, but commands without one keep their fingerprint.
func (e *Engine) scoreRepos(score string) []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(e.Project.Repos)) {
		word := func(s string) bool { return regexp.MustCompile(`\b` + s + `\b`).MatchString(score) }
		if word(config.RepoEnv(name)) || (word("Repos") && word(name)) {
			out = append(out, name)
		}
	}
	return out
}

// Fingerprint declared configuration, never capture the worker's inherited
// environment or persist credentials from agent.env in experiment history.
func (e *Engine) agentHash(a config.Agent) string {
	a.Env = nil
	var repos []config.Repo
	for _, name := range a.Repos {
		repos = append(repos, e.Project.Repos[name])
	}
	data, _ := json.Marshal(struct {
		Agent   config.Agent
		Harness config.HarnessDef
		Repos   []config.Repo `json:",omitempty"` // keeps older fingerprints valid
	}{a, e.Project.Harnesses[a.Harness], repos})
	return digest(data)
}

func (e *Engine) prepareExperiment(ctx context.Context, st *config.Step, rs *runState, batch *workspace.Batch) ([]byte, error) {
	pa := st.Parallel
	wd, err := e.resolveWorkdir(st.ID, pa.Workdir, rs.ctx)
	if err != nil {
		return nil, err
	}
	src, err := workspace.Resolve(ctx, wd)
	if err != nil {
		return nil, err
	}
	fingerprint, err := e.evaluatorHash(pa)
	if err != nil {
		return nil, err
	}
	x, err := e.Store.OpenExperiment(ctx, store.Experiment{
		Name: pa.Experiment, Flow: rs.ctx.Flow, Step: st.ID, Repo: src.Repo, Prefix: src.Prefix,
		Base: src.Commit, EvaluatorSHA256: fingerprint, Minimize: pa.Minimize,
	})
	if err != nil {
		return nil, err
	}
	src.Commit = x.Base
	src.EvaluationFiles = pa.EvaluationFiles
	src.Secrets = e.Store.Secrets
	if pa.MeasureSeed && x.SeedScore == nil {
		if _, err = e.measure(ctx, src, st, "", nil); err != nil {
			return nil, fmt.Errorf("seed: %w", err)
		}
		x, err = e.Store.Experiment(ctx, x.Name)
		if err != nil {
			return nil, err
		}
	}
	batch.Pinned = &src
	rs.ctx.Steps[st.ID].experiment = &x
	if x.Accepted == "" {
		return nil, nil
	}
	return workspace.ReadPatch(x.Patch, x.PatchSHA256)
}

// Promote is a manual decision about one step visit of a finished run. A
// winning branch is only eligible, never implicitly accepted or published.
func (e *Engine) Promote(ctx context.Context, id string, seq int) (store.Candidate, error) {
	return e.promote(ctx, id, seq, "manual")
}

func (e *Engine) promote(ctx context.Context, id string, seq int, source string) (c store.Candidate, resultErr error) {
	if id == "" || strings.ContainsAny(id, "%_") {
		return c, fmt.Errorf("expected a run ID or literal prefix")
	}
	run, err := e.Store.LookupRun(ctx, id)
	if err != nil {
		return c, err
	}
	if run.Status != store.StatusSucceeded {
		return c, fmt.Errorf("cannot promote a %s run", run.Status)
	}
	rows, err := e.Store.RunCandidates(ctx, run.ID)
	if err != nil {
		return c, err
	}
	for _, row := range rows {
		if row.Seq == seq && row.Winner {
			c = row
			break
		}
	}
	if c.Experiment == "" || c.Error != "" || c.Score == nil || c.Patch == "" {
		return c, fmt.Errorf("step %d has no eligible experiment winner", seq)
	}
	review, err := e.Store.StartReview(ctx, c.Attempt, source)
	if err != nil {
		return c, err
	}
	stage := "baseline"
	defer func() {
		if resultErr != nil {
			if logErr := e.Store.RejectReview(context.WithoutCancel(ctx), review, stage); logErr != nil {
				resultErr = errors.Join(resultErr, logErr)
			}
		}
	}()
	x, err := e.Store.Experiment(ctx, c.Experiment)
	if err != nil {
		return c, err
	}
	if x.Accepted != c.Parent || x.Generation != c.Generation {
		return c, fmt.Errorf("stale promotion: experiment baseline changed")
	}
	stage = "definition"
	st, err := e.experimentStep(x)
	if err != nil {
		return c, err
	}
	pa := st.Parallel
	if run.Flow != x.Flow || c.Step != x.Step || c.Base != x.Base || c.Repo != x.Repo {
		return c, fmt.Errorf("experiment definition or source changed")
	}
	stage = "improvement"
	if !pa.MeasureSeed && !improves(x, *c.Score) {
		return c, fmt.Errorf("score %g does not improve accepted score %g", *c.Score, *x.Score)
	}
	stage = "checkpoint"
	patch, err := workspace.ReadPatch(c.Patch, c.PatchSHA256)
	if err != nil {
		return c, err
	}
	if len(patch) == 0 || c.PatchSHA256 == x.PatchSHA256 {
		return c, fmt.Errorf("checkpoint has no new changes")
	}
	src := workspace.Source{Repo: x.Repo, Prefix: x.Prefix, Commit: x.Base, EvaluationFiles: pa.EvaluationFiles, Secrets: e.Store.Secrets}
	stage = "verification"
	if err := src.Verify(ctx, patch, pa.Verify, stepTimeout(st)); err != nil {
		return c, err
	}
	if pa.MeasureSeed {
		stage = "measurement"
		if x.SeedScore == nil || x.Score == nil {
			return c, fmt.Errorf("missing controlled baseline")
		}
		if c.VerifiedScore == nil {
			score, err := e.measure(ctx, src, st, c.Attempt, patch)
			if err != nil {
				return c, err
			}
			c.VerifiedScore = &score
		}
		stage = "improvement"
		c.Score = c.VerifiedScore
		if !improves(x, *c.Score) {
			return c, fmt.Errorf("replayed score %g does not improve baseline %g", *c.Score, *x.Score)
		}
		gap := *c.Score - *x.Score
		if x.Minimize {
			gap = -gap
		}
		if gap < pa.MinImprovement {
			return c, fmt.Errorf("improvement %g below required %g", gap, pa.MinImprovement)
		}
		if pa.RequireSeparation {
			stage = "separation"
			lo, hi, err := e.Store.SampleRange(ctx, x.Name, c.Attempt)
			if err != nil {
				return c, err
			}
			oldLo, oldHi, err := e.Store.SampleRange(ctx, x.Name, c.Parent)
			if err != nil {
				return c, err
			}
			if (!x.Minimize && lo <= oldHi) || (x.Minimize && hi >= oldLo) {
				return c, fmt.Errorf("measurement ranges overlap")
			}
		}
	}
	stage = "threshold"
	if !pa.MeetsThreshold(*c.Score) {
		return c, fmt.Errorf("score misses threshold %g", *pa.Threshold)
	}
	stage = "checkpoint"
	// Verification and scoring are external processes; refuse to advance
	// if the checkpoint changed or disappeared while they ran.
	if _, err := workspace.ReadPatch(c.Patch, c.PatchSHA256); err != nil {
		return c, err
	}
	stage = "definition"
	if _, err := e.experimentStep(x); err != nil {
		return c, err
	}
	stage = "commit"
	return c, e.Store.AcceptReviewed(ctx, c, review)
}

// Improves reports whether score beats the accepted baseline, if there is one.
func Improves(x store.Experiment, score float64) bool { return improves(x, score) }

func improves(x store.Experiment, score float64) bool {
	return x.Score == nil || (x.Minimize && score < *x.Score) || (!x.Minimize && score > *x.Score)
}
