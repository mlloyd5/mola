package config

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// KindParallel fans one prompt out to several branches and selects a winner.
const KindParallel = "parallel"

// Parallel selection modes.
const (
	SelectAll   = "all"
	SelectBest  = "best"
	SelectVote  = "vote"
	SelectJudge = "judge"
)

// Parallel configures a parallel step. Agent, Prompt, PromptFile and Workdir
// are defaults for every branch; each branch may override them.
type Parallel struct {
	MinImprovement    float64  `yaml:"min_improvement"`
	RequireSeparation bool     `yaml:"require_separation"`
	EvaluationInputs  []string `yaml:"evaluation_inputs"`
	EvaluationFiles   []string `yaml:"evaluation_files"`
	Blind             bool     `yaml:"blind"`
	Threshold         *float64 `yaml:"threshold"`
	MeasureSeed       bool     `yaml:"measure_seed"`
	AutoPromote       bool     `yaml:"auto_promote"`
	EvaluationVersion string   `yaml:"evaluation_version"` // explicit task, dependencies and environment version
	Branches          []Branch `yaml:"branches"`
	Count             int      `yaml:"count"` // number of branches; with branches, pads with default branches
	Agent             string   `yaml:"agent"`
	Prompt            string   `yaml:"prompt"`
	PromptFile        string   `yaml:"prompt_file"`
	Workdir           string   `yaml:"workdir"`
	Experiment        string   `yaml:"experiment"`   // stable name within the project's SQLite database
	Verify            string   `yaml:"verify"`       // independent shell check on a replay before manual promotion
	Checkpoint        string   `yaml:"checkpoint"`   // tracked: save a patch against the pinned base before scoring
	Worktree          bool     `yaml:"worktree"`     // run each branch in its own git worktree
	Select            string   `yaml:"select"`       // all (default) | best | vote | judge
	Score             string   `yaml:"score"`        // select: best — command run via sh -c in each branch's workdir
	Minimize          bool     `yaml:"minimize"`     // select: best — lower is better
	Judge             string   `yaml:"judge"`        // select: judge — agent name
	JudgePrompt       string   `yaml:"judge_prompt"` // select: judge — optional template
	VoteFields        []string `yaml:"vote_fields"`  // select: vote — vote on each of these JSON fields separately
	Quorum            int      `yaml:"quorum"`       // select: vote — branches that must agree (per field); else edge or failure
	Concurrency       int      `yaml:"concurrency"`  // max branches at once, 0 = all
	Repos             []string `yaml:"repos"`        // extra repos; writable ones get a worktree per branch
}

// Branch is one branch of a parallel step. Empty fields take the step's
// defaults; setting prompt or prompt_file replaces both prompt defaults.
type Branch struct {
	Agent      string `yaml:"agent"`
	Prompt     string `yaml:"prompt"`
	PromptFile string `yaml:"prompt_file"`
	Workdir    string `yaml:"workdir"`
}

func (pa *Parallel) MeetsThreshold(v float64) bool {
	return pa.Threshold == nil || (pa.Minimize && v <= *pa.Threshold) || (!pa.Minimize && v >= *pa.Threshold)
}

// SelectMode returns the selection mode, defaulting to all.
func (pa *Parallel) SelectMode() string {
	if pa.Select == "" {
		return SelectAll
	}
	return pa.Select
}

// Resolved returns the effective branches with defaults applied:
// max(count, len(branches)) of them, explicit branches first.
func (pa *Parallel) Resolved() []Branch {
	n := max(pa.Count, len(pa.Branches))
	out := make([]Branch, n)
	for i := range out {
		var b Branch
		if i < len(pa.Branches) {
			b = pa.Branches[i]
		}
		if b.Agent == "" {
			b.Agent = pa.Agent
		}
		if b.Prompt == "" && b.PromptFile == "" {
			b.Prompt, b.PromptFile = pa.Prompt, pa.PromptFile
		}
		if b.Workdir == "" {
			b.Workdir = pa.Workdir
		}
		out[i] = b
	}
	return out
}

var experimentName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

func (p *Project) validateParallel(st *Step) error {
	pa := st.Parallel
	if err := p.validateParallelRepos(st); err != nil {
		return err
	}
	if pa.Checkpoint != "" && (pa.Checkpoint != "tracked" || !pa.Worktree) {
		return fmt.Errorf("step %s: parallel: checkpoint must be tracked and requires worktree: true", st.ID)
	}
	if pa.Threshold != nil && (math.IsNaN(*pa.Threshold) || math.IsInf(*pa.Threshold, 0)) {
		return fmt.Errorf("step %s: threshold must be finite", st.ID)
	}
	if pa.MinImprovement < 0 || math.IsNaN(pa.MinImprovement) || math.IsInf(pa.MinImprovement, 0) || ((pa.MinImprovement != 0 || pa.RequireSeparation) && !pa.MeasureSeed) {
		return fmt.Errorf("step %s: min_improvement and require_separation need measured scores and a finite nonnegative margin", st.ID)
	}
	for _, path := range pa.EvaluationFiles {
		if !filepath.IsLocal(path) || path == "." || filepath.Clean(path) != path || strings.ContainsRune(path, 0) {
			return fmt.Errorf("step %s: evaluation_files must be literal relative Git paths", st.ID)
		}
	}
	if pa.AutoPromote && (!pa.MeasureSeed || strings.TrimSpace(pa.EvaluationVersion) == "") {
		return fmt.Errorf("step %s: auto_promote requires measure_seed and evaluation_version", st.ID)
	}
	if pa.MeasureSeed && (strings.Contains(pa.Score, "{{") || strings.Contains(pa.Score, "MOLA_")) {
		return fmt.Errorf("step %s: measure_seed requires a standalone score command", st.ID)
	}
	if pa.Experiment != "" {
		if !experimentName.MatchString(pa.Experiment) {
			return fmt.Errorf("step %s: invalid experiment name %q", st.ID, pa.Experiment)
		}
		if pa.Checkpoint != "tracked" || pa.SelectMode() != SelectBest || strings.TrimSpace(pa.Verify) == "" {
			return fmt.Errorf("step %s: experiments require worktree: true, checkpoint: tracked, select: best and verify", st.ID)
		}
		if strings.Contains(pa.Verify, "MOLA_REPO_") {
			return fmt.Errorf("step %s: verify does not receive MOLA_REPO_ variables", st.ID)
		}
		for _, b := range pa.Branches {
			if b.Workdir != "" {
				return fmt.Errorf("step %s: set one shared parallel.workdir for an experiment", st.ID)
			}
		}
	} else if pa.Verify != "" || pa.MeasureSeed || pa.EvaluationVersion != "" || len(pa.EvaluationFiles) > 0 || len(pa.EvaluationInputs) > 0 {
		return fmt.Errorf("step %s: verify requires an experiment", st.ID)
	}
	if pa.Count < 0 || pa.Concurrency < 0 {
		return fmt.Errorf("step %s: parallel: count and concurrency must be >= 0", st.ID)
	}
	if pa.Count > 0 && len(pa.Branches) > pa.Count {
		return fmt.Errorf("step %s: parallel: count %d is less than the %d branches listed", st.ID, pa.Count, len(pa.Branches))
	}
	if pa.Prompt != "" && pa.PromptFile != "" {
		return fmt.Errorf("step %s: parallel: set at most one of prompt or prompt_file", st.ID)
	}
	branches := pa.Resolved()
	if len(branches) == 0 {
		return fmt.Errorf("step %s: parallel: needs count or branches", st.ID)
	}
	for i, b := range pa.Branches {
		if b.Prompt != "" && b.PromptFile != "" {
			return fmt.Errorf("step %s: parallel branch %d: set at most one of prompt or prompt_file", st.ID, i)
		}
	}
	for i, b := range branches {
		if b.Agent == "" {
			return fmt.Errorf("step %s: parallel branch %d: no agent (set agent on the branch or the parallel block)", st.ID, i)
		}
		if _, ok := p.Agents[b.Agent]; !ok {
			return fmt.Errorf("step %s: parallel branch %d: unknown agent %q", st.ID, i, b.Agent)
		}
		pool := p.Agents[b.Agent]
		if pool.Reward == RewardWinner && pa.SelectMode() == SelectAll {
			return fmt.Errorf("step %s: winner reward requires a competition", st.ID)
		}
		if (pool.Reward == RewardImprovement || pool.Reward == RewardVerified) && !pa.MeasureSeed {
			return fmt.Errorf("step %s: %s requires measure_seed", st.ID, pool.Reward)
		}
		if pool.Reward == RewardPromoted && pa.Experiment == "" {
			return fmt.Errorf("step %s: promoted reward requires an experiment", st.ID)
		}
		if pool.Reward == RewardScore && (pa.SelectMode() != SelectBest || pool.RewardObjective != "") {
			return fmt.Errorf("step %s: branch score reward requires select: best without reward_objective", st.ID)
		}
		if pa.Experiment != "" && pa.Workdir == "" && p.Agents[b.Agent].Workdir != "" {
			return fmt.Errorf("step %s: set parallel.workdir explicitly for an experiment with agent workdirs", st.ID)
		}
		if (b.Prompt == "") == (b.PromptFile == "") {
			return fmt.Errorf("step %s: parallel branch %d: needs exactly one of prompt or prompt_file", st.ID, i)
		}
		if b.PromptFile != "" {
			if _, e := os.Stat(filepath.Join(p.Dir, b.PromptFile)); e != nil {
				return fmt.Errorf("step %s: parallel branch %d: prompt_file: %w", st.ID, i, e)
			}
		}
	}
	if err := p.checkSharedWorkdir(st); err != nil {
		return err
	}
	mode := pa.SelectMode()
	switch mode {
	case SelectAll, SelectVote:
	case SelectBest:
		if pa.Score == "" {
			return fmt.Errorf("step %s: parallel: select: best needs score", st.ID)
		}
	case SelectJudge:
		if pa.Judge == "" {
			return fmt.Errorf("step %s: parallel: select: judge needs judge", st.ID)
		}
		if _, ok := p.Agents[pa.Judge]; !ok {
			return fmt.Errorf("step %s: parallel: unknown judge agent %q", st.ID, pa.Judge)
		}
	default:
		return fmt.Errorf("step %s: parallel: select must be all, best, vote or judge", st.ID)
	}
	if pa.Threshold != nil && mode != SelectBest {
		return fmt.Errorf("step %s: threshold requires select: best", st.ID)
	}
	if r := p.Agents[pa.Judge].Reward; r == RewardWinner || DecisionReward(r) {
		return fmt.Errorf("step %s: judge cannot receive a candidate reward", st.ID)
	}
	if pa.Score != "" && mode != SelectBest {
		return fmt.Errorf("step %s: parallel: score only applies to select: best", st.ID)
	}
	if (len(pa.VoteFields) > 0 || pa.Quorum != 0) && mode != SelectVote {
		return fmt.Errorf("step %s: parallel: vote_fields and quorum only apply to select: vote", st.ID)
	}
	if pa.Quorum < 0 || pa.Quorum > len(branches) {
		return fmt.Errorf("step %s: parallel: quorum must be between 1 and the %d branches", st.ID, len(branches))
	}
	seen := map[string]bool{}
	for _, f := range pa.VoteFields {
		if strings.TrimSpace(f) == "" || seen[f] {
			return fmt.Errorf("step %s: parallel: vote_fields must be distinct, non-empty names", st.ID)
		}
		seen[f] = true
	}
	if (pa.Judge != "" || pa.JudgePrompt != "" || pa.Blind) && mode != SelectJudge {
		return fmt.Errorf("step %s: parallel: judge only applies to select: judge", st.ID)
	}
	return nil
}
