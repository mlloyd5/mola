package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

// A candidate is one branch of one visit to a parallel step. The same step
// can be revisited, so its name alone is not an experiment identifier.
type Candidate struct {
	Generation    int      `json:"parent_generation,omitempty"`
	VerifiedScore *float64 `json:"replayed_score,omitempty"`
	Experiment    string   `json:"experiment,omitempty"`
	Attempt       string   `json:"attempt,omitempty"`
	Parent        string   `json:"parent,omitempty"`
	PromptSHA256  string   `json:"prompt_sha256,omitempty"`
	AgentSHA256   string   `json:"agent_sha256,omitempty"`
	PromotedAt    string   `json:"promoted_at,omitempty"`
	Patch         string   `json:"patch,omitempty"`
	PatchSHA256   string   `json:"patch_sha256,omitempty"`
	RunID         string   `json:"run_id"`
	Seq           int      `json:"seq"`
	Step          string   `json:"step"`
	Index         int      `json:"index"`
	Selection     string   `json:"selection"`
	Winner        bool     `json:"winner"`
	Agent         string   `json:"agent"`
	Harness       string   `json:"harness"`
	Model         string   `json:"model,omitempty"`
	Output        string   `json:"output"`
	Error         string   `json:"error,omitempty"`
	Score         *float64 `json:"score,omitempty"`
	CostUSD       float64  `json:"cost_usd"`
	Workdir       string   `json:"workdir,omitempty"`
	Backend       string   `json:"backend,omitempty"`
	Repo          string   `json:"repo,omitempty"`
	Worktree      string   `json:"worktree,omitempty"`
	Branch        string   `json:"branch,omitempty"`
	Base          string   `json:"base_commit,omitempty"`
	Head          string   `json:"head_commit,omitempty"`
	State         string   `json:"checkout_state,omitempty"` // at inspection, not current status
	// Repos are the branch's worktrees of writable project repos (repos:)
	// outside its main checkout.
	Repos []RepoCheckout `json:"repos,omitempty"`
	// Filters is workspace.Checkout.Filters, nil if an older Mola saved the
	// candidate.
	Filters map[string]string `json:"-"`
}

// RepoCheckout is one extra worktree of a candidate, named after the repo
// declared in mola.yaml.
type RepoCheckout struct {
	Name     string            `json:"name"`
	Backend  string            `json:"backend"`
	Repo     string            `json:"repo"`
	Worktree string            `json:"worktree"`
	Branch   string            `json:"branch"`
	Base     string            `json:"base_commit"`
	Head     string            `json:"head_commit,omitempty"`
	State    string            `json:"checkout_state,omitempty"`
	Filters  map[string]string `json:"-"` // as in Candidate
}

// Clean reports whether the main checkout and every repo checkout were
// clean at inspection.
func (c Candidate) Clean() bool {
	if c.State != "clean" {
		return false
	}
	for _, r := range c.Repos {
		if r.State != "clean" {
			return false
		}
	}
	return true
}

const candidateSchema = `
CREATE TABLE IF NOT EXISTS candidates (
 run_id TEXT NOT NULL, seq INTEGER NOT NULL, branch_index INTEGER NOT NULL,
 selection TEXT NOT NULL, winner INTEGER NOT NULL, agent TEXT NOT NULL,
 harness TEXT NOT NULL, model TEXT NOT NULL, output TEXT NOT NULL, error TEXT NOT NULL,
 score REAL, cost_usd REAL NOT NULL, workdir TEXT NOT NULL, backend TEXT NOT NULL,
 repo TEXT NOT NULL, worktree TEXT NOT NULL, branch TEXT NOT NULL,
 base_commit TEXT NOT NULL, head_commit TEXT NOT NULL, checkout_state TEXT NOT NULL,
 PRIMARY KEY(run_id, seq, branch_index),
 FOREIGN KEY(run_id, seq) REFERENCES steps(run_id, seq)
);
CREATE TABLE IF NOT EXISTS candidate_repos (
 run_id TEXT NOT NULL, seq INTEGER NOT NULL, branch_index INTEGER NOT NULL, name TEXT NOT NULL,
 backend TEXT NOT NULL, repo TEXT NOT NULL, worktree TEXT NOT NULL, branch TEXT NOT NULL,
 base_commit TEXT NOT NULL, head_commit TEXT NOT NULL, checkout_state TEXT NOT NULL,
 PRIMARY KEY(run_id, seq, branch_index, name),
 FOREIGN KEY(run_id, seq, branch_index) REFERENCES candidates(run_id, seq, branch_index)
);
CREATE TABLE IF NOT EXISTS candidate_patches (
 run_id TEXT NOT NULL, seq INTEGER NOT NULL, branch_index INTEGER NOT NULL,
 path TEXT NOT NULL, sha256 TEXT NOT NULL,
 PRIMARY KEY(run_id, seq, branch_index),
 FOREIGN KEY(run_id, seq, branch_index) REFERENCES candidates(run_id, seq, branch_index)
);
`

// candidateFilterMigration adds the Git filters that Mola may run in a worktree,
// as JSON. It is empty for candidates from before.
const candidateFilterMigration = `
ALTER TABLE candidates ADD COLUMN filters TEXT NOT NULL DEFAULT '';
ALTER TABLE candidate_repos ADD COLUMN filters TEXT NOT NULL DEFAULT '';
`

func filtersJSON(filters map[string]string) string {
	if filters == nil {
		return ""
	}
	b, _ := json.Marshal(filters)
	return string(b)
}

func parseFilters(s string) (filters map[string]string, err error) {
	if s != "" {
		err = json.Unmarshal([]byte(s), &filters)
	}
	return filters, err
}

func (s *Store) insertCandidates(ctx context.Context, tx *sql.Tx, st *StepRecord, candidates []Candidate) error {
	for _, c := range candidates {
		_, err := tx.ExecContext(ctx, `INSERT INTO candidates (
			run_id,seq,branch_index,selection,winner,agent,harness,model,output,error,score,cost_usd,
			workdir,backend,repo,worktree,branch,base_commit,head_commit,checkout_state,filters)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			st.RunID, st.Seq, c.Index, c.Selection, c.Winner, c.Agent, c.Harness, c.Model, s.Secrets.RedactJSON(c.Output), s.Secrets.Redact(c.Error), c.Score, c.CostUSD,
			c.Workdir, c.Backend, c.Repo, c.Worktree, c.Branch, c.Base, c.Head, c.State, filtersJSON(c.Filters))
		if err != nil {
			return err
		}
		for _, r := range c.Repos {
			_, err = tx.ExecContext(ctx, `INSERT INTO candidate_repos
				(run_id,seq,branch_index,name,backend,repo,worktree,branch,base_commit,head_commit,checkout_state,filters)
				VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, st.RunID, st.Seq, c.Index, r.Name, r.Backend, r.Repo, r.Worktree, r.Branch, r.Base, r.Head, r.State, filtersJSON(r.Filters))
			if err != nil {
				return err
			}
		}
		if c.Experiment != "" {
			id := fmt.Sprintf("%s:%d:%d", st.RunID, st.Seq, c.Index)
			_, err = tx.ExecContext(ctx, `INSERT INTO experiment_attempts
				(id,experiment,run_id,seq,branch_index,parent,prompt_sha256,agent_sha256)
				VALUES(?,?,?,?,?,?,?,?)`, id, c.Experiment, st.RunID, st.Seq, c.Index, c.Parent, c.PromptSHA256, c.AgentSHA256)
			if err == nil {
				_, err = tx.ExecContext(ctx, "INSERT INTO attempt_generation VALUES(?,?)", id, c.Generation)
			}
			if err != nil {
				return err
			}
		}
		if c.Patch != "" {
			_, err = tx.ExecContext(ctx, `INSERT INTO candidate_patches (run_id,seq,branch_index,path,sha256) VALUES(?,?,?,?,?)`, st.RunID, st.Seq, c.Index, c.Patch, c.PatchSHA256)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) RunCandidates(ctx context.Context, runID string) ([]Candidate, error) {
	return s.candidates(ctx, "WHERE c.run_id=? ORDER BY c.seq,c.branch_index", runID)
}

func (s *Store) ExperimentCandidates(ctx context.Context, name string) ([]Candidate, error) {
	return s.candidates(ctx, "WHERE a.experiment=? ORDER BY s.started_at,c.run_id,c.seq,c.branch_index", name)
}

func (s *Store) RecentCandidates(ctx context.Context, name string, limit int) ([]Candidate, error) {
	return s.candidates(ctx, "WHERE a.experiment=? ORDER BY a.rowid DESC LIMIT ?", name, limit)
}

func (s *Store) candidates(ctx context.Context, filter string, values ...any) ([]Candidate, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.run_id,c.seq,s.step,c.branch_index,c.selection,c.winner,
		c.agent,c.harness,c.model,c.output,c.error,c.score,c.cost_usd,c.workdir,c.backend,c.repo,c.worktree,
		c.branch,c.base_commit,c.head_commit,c.checkout_state,c.filters,coalesce(p.path,''),coalesce(p.sha256,''),
		coalesce(a.experiment,''),coalesce(a.id,''),coalesce(a.parent,''),coalesce(a.prompt_sha256,''),coalesce(a.agent_sha256,''),coalesce(a.promoted_at,''),coalesce(g.generation,0),m.score
		FROM candidates c JOIN steps s USING(run_id,seq)
		LEFT JOIN candidate_patches p USING(run_id,seq,branch_index)
		LEFT JOIN experiment_attempts a USING(run_id,seq,branch_index)
        LEFT JOIN attempt_generation g ON g.attempt=a.id
        LEFT JOIN measurements m ON m.attempt=a.id AND m.experiment=a.experiment `+filter, values...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Candidate{}
	for rows.Next() {
		var c Candidate
		var filters string
		if err := rows.Scan(&c.RunID, &c.Seq, &c.Step, &c.Index, &c.Selection, &c.Winner, &c.Agent, &c.Harness, &c.Model,
			&c.Output, &c.Error, &c.Score, &c.CostUSD, &c.Workdir, &c.Backend, &c.Repo, &c.Worktree, &c.Branch, &c.Base, &c.Head, &c.State, &filters, &c.Patch, &c.PatchSHA256,
			&c.Experiment, &c.Attempt, &c.Parent, &c.PromptSHA256, &c.AgentSHA256, &c.PromotedAt, &c.Generation, &c.VerifiedScore); err != nil {
			return nil, err
		}
		if c.Filters, err = parseFilters(filters); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return out, s.attachRepos(ctx, out)
}

// attachRepos fills in each candidate's extra repo checkouts.
func (s *Store) attachRepos(ctx context.Context, cs []Candidate) error {
	type key struct {
		run        string
		seq, index int
	}
	at := map[key]int{}
	runs := map[string]bool{}
	for i, c := range cs {
		at[key{c.RunID, c.Seq, c.Index}] = i
		runs[c.RunID] = true
	}
	for run := range runs {
		rows, err := s.db.QueryContext(ctx, `SELECT seq,branch_index,name,backend,repo,worktree,branch,base_commit,head_commit,checkout_state,filters
			FROM candidate_repos WHERE run_id=? ORDER BY seq,branch_index,name`, run)
		if err != nil {
			return err
		}
		for rows.Next() {
			var seq, index int
			var r RepoCheckout
			var filters string
			err := rows.Scan(&seq, &index, &r.Name, &r.Backend, &r.Repo, &r.Worktree, &r.Branch, &r.Base, &r.Head, &r.State, &filters)
			if err == nil {
				r.Filters, err = parseFilters(filters)
			}
			if err != nil {
				rows.Close()
				return err
			}
			if i, ok := at[key{run, seq, index}]; ok {
				cs[i].Repos = append(cs[i].Repos, r)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
