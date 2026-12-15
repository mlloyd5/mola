package store

import (
	"context"
	"database/sql"
	"fmt"
)

const experimentSchema = `
CREATE TABLE IF NOT EXISTS experiments (
 name TEXT PRIMARY KEY, flow TEXT NOT NULL, step TEXT NOT NULL,
 repo TEXT NOT NULL, prefix TEXT NOT NULL, base_commit TEXT NOT NULL,
 evaluator_sha256 TEXT NOT NULL, minimize INTEGER NOT NULL,
 accepted TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS experiment_attempts (
 id TEXT PRIMARY KEY, experiment TEXT NOT NULL REFERENCES experiments(name),
 run_id TEXT NOT NULL, seq INTEGER NOT NULL, branch_index INTEGER NOT NULL,
 parent TEXT NOT NULL, prompt_sha256 TEXT NOT NULL, agent_sha256 TEXT NOT NULL,
 promoted_at TEXT NOT NULL DEFAULT '',
 UNIQUE(run_id,seq,branch_index),
 FOREIGN KEY(run_id,seq,branch_index) REFERENCES candidates(run_id,seq,branch_index)
);
CREATE TABLE IF NOT EXISTS attempt_generation (
 attempt TEXT PRIMARY KEY REFERENCES experiment_attempts(id), generation INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS baseline_history (
 experiment TEXT NOT NULL, generation INTEGER NOT NULL, previous TEXT NOT NULL,
 accepted TEXT NOT NULL, action TEXT NOT NULL, created_at TEXT NOT NULL,
 PRIMARY KEY(experiment,generation)
);
CREATE TABLE IF NOT EXISTS measurements (
 experiment TEXT NOT NULL, attempt TEXT NOT NULL, score REAL NOT NULL, samples TEXT NOT NULL,
 created_at TEXT NOT NULL, PRIMARY KEY(experiment,attempt)
);
CREATE INDEX IF NOT EXISTS attempts_experiment ON experiment_attempts(experiment);
`

// Experiment is the definition and the currently accepted attempt, read in a
// single snapshot. The original base never moves, even when repo HEAD does.
type Experiment struct {
	Generation      int      `json:"generation"`
	SeedScore       *float64 `json:"seed_score,omitempty"`
	Name            string   `json:"name"`
	Flow            string   `json:"flow"`
	Step            string   `json:"step"`
	Repo            string   `json:"repo"`
	Prefix          string   `json:"prefix"`
	Base            string   `json:"base_commit"`
	EvaluatorSHA256 string   `json:"evaluator_sha256"`
	Minimize        bool     `json:"minimize"`
	Accepted        string   `json:"accepted,omitempty"`
	Score           *float64 `json:"score,omitempty"`
	Patch           string   `json:"patch,omitempty"`
	PatchSHA256     string   `json:"patch_sha256,omitempty"`
}

// OpenExperiment pins the first writer's base. A concurrent promotion may
// supersede the snapshot, but cannot change the parent halfway through a run.
func (s *Store) OpenExperiment(ctx context.Context, def Experiment) (Experiment, error) {
	_, err := s.db.ExecContext(ctx, `INSERT INTO experiments(name,flow,step,repo,prefix,base_commit,evaluator_sha256,minimize)
		VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(name) DO NOTHING`, def.Name, def.Flow, def.Step, def.Repo, def.Prefix, def.Base, def.EvaluatorSHA256, def.Minimize)
	if err != nil {
		return Experiment{}, err
	}
	x, err := s.Experiment(ctx, def.Name)
	if err != nil {
		return Experiment{}, err
	}
	if x.Flow != def.Flow || x.Step != def.Step || x.Repo != def.Repo || x.Prefix != def.Prefix || x.EvaluatorSHA256 != def.EvaluatorSHA256 || x.Minimize != def.Minimize {
		return Experiment{}, fmt.Errorf("experiment %q is bound to a different flow, step, checkout or evaluator; use a new name", def.Name)
	}
	return x, nil
}

const experimentQuery = `SELECT e.name,e.flow,e.step,e.repo,e.prefix,e.base_commit,e.evaluator_sha256,e.minimize,e.accepted,
 coalesce((SELECT MAX(generation) FROM baseline_history WHERE experiment=e.name),0),
 (SELECT score FROM measurements WHERE experiment=e.name AND attempt=''),
 coalesce((SELECT score FROM measurements WHERE experiment=e.name AND attempt=e.accepted),c.score),coalesce(p.path,''),coalesce(p.sha256,'') FROM experiments e
 LEFT JOIN experiment_attempts a ON a.id=e.accepted
 LEFT JOIN candidates c ON c.run_id=a.run_id AND c.seq=a.seq AND c.branch_index=a.branch_index
 LEFT JOIN candidate_patches p ON p.run_id=a.run_id AND p.seq=a.seq AND p.branch_index=a.branch_index`

func scanExperiment(row scanner) (Experiment, error) {
	var x Experiment
	err := row.Scan(&x.Name, &x.Flow, &x.Step, &x.Repo, &x.Prefix, &x.Base, &x.EvaluatorSHA256, &x.Minimize, &x.Accepted, &x.Generation, &x.SeedScore, &x.Score, &x.Patch, &x.PatchSHA256)
	if err == nil && x.Accepted != "" && (x.Score == nil || x.Patch == "" || x.PatchSHA256 == "") {
		err = fmt.Errorf("experiment %q has an incomplete baseline", x.Name)
	}
	return x, err
}

func (s *Store) Experiment(ctx context.Context, name string) (Experiment, error) {
	x, err := scanExperiment(s.db.QueryRowContext(ctx, experimentQuery+" WHERE e.name=?", name))
	if err == sql.ErrNoRows {
		return x, fmt.Errorf("unknown experiment %q", name)
	}
	return x, err
}

func (s *Store) Experiments(ctx context.Context) ([]Experiment, error) {
	rows, err := s.db.QueryContext(ctx, experimentQuery+" ORDER BY e.name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Experiment{}
	for rows.Next() {
		x, err := scanExperiment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// Accept advances exactly one generation after verification. Never hold a
// SQLite write lock while running Git or user-supplied verification code.
func (s *Store) Accept(ctx context.Context, c Candidate) error {
	return s.AcceptReviewed(ctx, c, 0)
}

func (s *Store) AcceptReviewed(ctx context.Context, c Candidate, review int64) error {
	return s.advance(ctx, c.Experiment, c.Generation, c.Parent, c.Attempt, "promote", review)
}

func (s *Store) Rollback(ctx context.Context, x Experiment, target string) error {
	if x.Accepted == target {
		return fmt.Errorf("already at requested baseline")
	}
	return s.advance(ctx, x.Name, x.Generation, x.Accepted, target, "rollback", 0)
}

func (s *Store) advance(ctx context.Context, name string, generation int, parent, target, action string, review int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Compare generation as well as ID: A -> B -> A must not revive old proposals.
	res, err := tx.ExecContext(ctx, `UPDATE experiments SET accepted=? WHERE name=? AND accepted=?
 AND coalesce((SELECT max(generation) FROM baseline_history WHERE experiment=?),0)=?`, target, name, parent, name, generation)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return fmt.Errorf("stale promotion: experiment baseline changed")
	}
	stamp := now()
	if action == "promote" {
		res, err = tx.ExecContext(ctx, `UPDATE experiment_attempts SET promoted_at=? WHERE id=? AND experiment=? AND parent=? AND promoted_at=''
 AND coalesce((SELECT generation FROM attempt_generation WHERE attempt=?),0)=?`, stamp, target, name, parent, target, generation)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return fmt.Errorf("invalid attempt %q", target)
		}
	} else if target != "" {
		var ok int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM experiment_attempts WHERE experiment=? AND id=? AND promoted_at!=''`, name, target).Scan(&ok); err != nil {
			return fmt.Errorf("not a previously promoted attempt: %w", err)
		}
	}
	if action == "promote" {
		if review != 0 {
			if err = approve(ctx, tx, review, target); err != nil {
				return err
			}
		}
		// A rollback never rewrites the reward earned by a prior generation.
		if err := settleDecision(ctx, tx, target); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO baseline_history VALUES(?,?,?,?,?,?)`, name, generation+1, parent, target, action, stamp); err != nil {
		return err
	}
	return tx.Commit()
}
