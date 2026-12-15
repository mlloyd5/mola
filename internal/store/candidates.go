package store

import (
	"context"
	"database/sql"
)

// A candidate is one branch of one visit to a parallel step. The same step
// can be revisited, so its name alone is not an experiment identifier.
type Candidate struct {
	RunID     string   `json:"run_id"`
	Seq       int      `json:"seq"`
	Step      string   `json:"step"`
	Index     int      `json:"index"`
	Selection string   `json:"selection"`
	Winner    bool     `json:"winner"`
	Agent     string   `json:"agent"`
	Harness   string   `json:"harness"`
	Model     string   `json:"model,omitempty"`
	Output    string   `json:"output"`
	Error     string   `json:"error,omitempty"`
	Score     *float64 `json:"score,omitempty"`
	CostUSD   float64  `json:"cost_usd"`
	Workdir   string   `json:"workdir,omitempty"`
	Backend   string   `json:"backend,omitempty"`
	Repo      string   `json:"repo,omitempty"`
	Worktree  string   `json:"worktree,omitempty"`
	Branch    string   `json:"branch,omitempty"`
	Base      string   `json:"base_commit,omitempty"`
	Head      string   `json:"head_commit,omitempty"`
	State     string   `json:"checkout_state,omitempty"` // at inspection, not current status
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
`

func insertCandidates(ctx context.Context, tx *sql.Tx, st *StepRecord, candidates []Candidate) error {
	for _, c := range candidates {
		_, err := tx.ExecContext(ctx, `INSERT INTO candidates (
			run_id,seq,branch_index,selection,winner,agent,harness,model,output,error,score,cost_usd,
			workdir,backend,repo,worktree,branch,base_commit,head_commit,checkout_state)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			st.RunID, st.Seq, c.Index, c.Selection, c.Winner, c.Agent, c.Harness, c.Model, c.Output, c.Error, c.Score, c.CostUSD,
			c.Workdir, c.Backend, c.Repo, c.Worktree, c.Branch, c.Base, c.Head, c.State)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) RunCandidates(ctx context.Context, runID string) ([]Candidate, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.run_id,c.seq,s.step,c.branch_index,c.selection,c.winner,
		c.agent,c.harness,c.model,c.output,c.error,c.score,c.cost_usd,c.workdir,c.backend,c.repo,c.worktree,
		c.branch,c.base_commit,c.head_commit,c.checkout_state
		FROM candidates c JOIN steps s USING(run_id,seq) WHERE c.run_id=? ORDER BY c.seq,c.branch_index`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Candidate{}
	for rows.Next() {
		var c Candidate
		if err := rows.Scan(&c.RunID, &c.Seq, &c.Step, &c.Index, &c.Selection, &c.Winner, &c.Agent, &c.Harness, &c.Model,
			&c.Output, &c.Error, &c.Score, &c.CostUSD, &c.Workdir, &c.Backend, &c.Repo, &c.Worktree, &c.Branch, &c.Base, &c.Head, &c.State); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
