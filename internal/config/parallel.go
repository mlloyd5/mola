package config

import (
	"fmt"
	"os"
	"path/filepath"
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
	Branches    []Branch `yaml:"branches"`
	Count       int      `yaml:"count"` // number of branches; with branches, pads with default branches
	Agent       string   `yaml:"agent"`
	Prompt      string   `yaml:"prompt"`
	PromptFile  string   `yaml:"prompt_file"`
	Workdir     string   `yaml:"workdir"`
	Worktree    bool     `yaml:"worktree"`     // run each branch in its own git worktree
	Select      string   `yaml:"select"`       // all (default) | best | vote | judge
	Score       string   `yaml:"score"`        // select: best — command run via sh -c in each branch's workdir
	Minimize    bool     `yaml:"minimize"`     // select: best — lower is better
	Judge       string   `yaml:"judge"`        // select: judge — agent name
	JudgePrompt string   `yaml:"judge_prompt"` // select: judge — optional template
	Concurrency int      `yaml:"concurrency"`  // max branches at once, 0 = all
}

// Branch is one branch of a parallel step. Empty fields take the step's
// defaults; setting prompt or prompt_file replaces both prompt defaults.
type Branch struct {
	Agent      string `yaml:"agent"`
	Prompt     string `yaml:"prompt"`
	PromptFile string `yaml:"prompt_file"`
	Workdir    string `yaml:"workdir"`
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

func (p *Project) validateParallel(st *Step) error {
	pa := st.Parallel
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
		if (b.Prompt == "") == (b.PromptFile == "") {
			return fmt.Errorf("step %s: parallel branch %d: needs exactly one of prompt or prompt_file", st.ID, i)
		}
		if b.PromptFile != "" {
			if _, e := os.Stat(filepath.Join(p.Dir, b.PromptFile)); e != nil {
				return fmt.Errorf("step %s: parallel branch %d: prompt_file: %w", st.ID, i, e)
			}
		}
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
	if pa.Score != "" && mode != SelectBest {
		return fmt.Errorf("step %s: parallel: score only applies to select: best", st.ID)
	}
	if (pa.Judge != "" || pa.JudgePrompt != "") && mode != SelectJudge {
		return fmt.Errorf("step %s: parallel: judge only applies to select: judge", st.ID)
	}
	return nil
}
