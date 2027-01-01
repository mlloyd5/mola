package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Negative branch indices are ordinary prompts (-1) and judges (-2).
const invocationSchema = `
CREATE TABLE IF NOT EXISTS invocations(
 run_id TEXT NOT NULL, seq INTEGER NOT NULL, branch_index INTEGER NOT NULL,
 step TEXT NOT NULL,agent TEXT NOT NULL,harness TEXT NOT NULL,model TEXT NOT NULL,
 prompt_sha256 TEXT NOT NULL,agent_sha256 TEXT NOT NULL,pull_id INTEGER,
 reward_mode TEXT NOT NULL,cost_weight REAL NOT NULL,
 started_at TEXT NOT NULL,finished_at TEXT NOT NULL DEFAULT '',outcome TEXT NOT NULL DEFAULT 'running',
 cost_usd REAL NOT NULL DEFAULT 0,cost_known INTEGER NOT NULL DEFAULT 0,
 input_tokens INTEGER NOT NULL DEFAULT 0,output_tokens INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(run_id,seq,branch_index)
);
CREATE TABLE IF NOT EXISTS reward_ranges(pull_id INTEGER PRIMARY KEY,low REAL NOT NULL,high REAL NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS invocation_pull ON invocations(pull_id);
CREATE TRIGGER IF NOT EXISTS reconcile_calls AFTER UPDATE OF status ON runs
WHEN NEW.status!='running'
BEGIN
 UPDATE invocations SET outcome='interrupted',finished_at=NEW.finished_at,cost_known=0 WHERE run_id=NEW.id AND outcome='running';
END;
CREATE TRIGGER IF NOT EXISTS fence_calls BEFORE INSERT ON invocations
WHEN NOT EXISTS (SELECT 1 FROM runs WHERE id=NEW.run_id AND status='running')
 OR EXISTS (SELECT 1 FROM inbox WHERE run_id=NEW.run_id AND state!='running')
BEGIN
 SELECT RAISE(ABORT,'run is not active');
END;
`

type Invocation struct {
	Range      []float64 `json:"-"`
	RunID      string    `json:"run_id"`
	Seq        int       `json:"seq"`
	Branch     int       `json:"branch"`
	Step       string    `json:"step"`
	Agent      string    `json:"agent"`
	Harness    string    `json:"harness"`
	Model      string    `json:"model,omitempty"`
	PromptHash string    `json:"prompt_sha256"`
	AgentHash  string    `json:"agent_sha256"`
	PullID     int64     `json:"pull_id,omitempty"`
	RewardMode string    `json:"reward_mode,omitempty"`
	CostWeight float64   `json:"-"`
	Started    string    `json:"started_at"`
	Finished   string    `json:"finished_at,omitempty"`
	Outcome    string    `json:"outcome"`
	Cost       float64   `json:"cost_usd"`
	Known      bool      `json:"cost_known"`
	Estimated  bool      `json:"cost_estimated,omitempty"` // Mola's own estimate, not the CLI's report
	Input      int64     `json:"input_tokens,omitempty"`
	Output     int64     `json:"output_tokens,omitempty"`
	CacheRead  int64     `json:"cache_read_tokens,omitempty"`
	SessionID  string    `json:"session_id,omitempty"`
	Turns      int       `json:"turns,omitempty"`
	Detail     string    `json:"detail,omitempty"`  // why, when the outcome isn't ok
	Denials    []string  `json:"denials,omitempty"` // tool calls the CLI refused
	Prompt     string    `json:"-"`                 // saved at the start, unless empty

	// For the daily cap, only at the start (see cap.go).
	Cap   float64 `json:"-"` // 0 if there is none
	Limit float64 `json:"-"` // the agent's limits.usd, 0 if it has none
	Free  bool    `json:"-"` // the call can't cost anything
}

// maxDetail bounds what one call's explanation can add to the log.
const maxDetail = 2000

func (s *Store) detail(text string) string {
	text = s.Secrets.Redact(text)
	if len(text) > maxDetail {
		text = strings.ToValidUTF8(text[:maxDetail], "") + "…"
	}
	return text
}

// denials redacts each entry on its own. Redacting the array could replace it
// with a marker, which isn't a list.
func (s *Store) denials(list []string) (string, error) {
	if len(list) == 0 {
		return "", nil
	}
	clean := make([]string, len(list))
	for i, d := range list {
		clean[i] = s.Secrets.Redact(d)
	}
	b, err := json.Marshal(clean)
	return string(b), err
}

func (s *Store) StartInvocation(ctx context.Context, i Invocation) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	at := time.Now()
	// Writing first takes the write lock, so what is counted below holds until
	// the commit, whichever process starts the next call.
	_, err = tx.ExecContext(ctx, `INSERT INTO invocations(run_id,seq,branch_index,step,agent,harness,model,prompt_sha256,agent_sha256,pull_id,reward_mode,cost_weight,started_at,reserve_usd)
 VALUES(?,?,?,?,?,?,?,?,?,nullif(?,0),?,?,?,`+reserveSQL+`)`,
		append([]any{i.RunID, i.Seq, i.Branch, i.Step, i.Agent, i.Harness, i.Model, i.PromptHash, i.AgentHash, i.PullID, i.RewardMode, i.CostWeight, at.UTC().Format(ts)}, i.reserveArgs()...)...)
	if err != nil {
		return err
	}
	if len(i.Range) == 2 {
		if _, err = tx.ExecContext(ctx, "INSERT INTO reward_ranges VALUES(?,?,?)", i.PullID, i.Range[0], i.Range[1]); err != nil {
			return err
		}
	}
	if i.Prompt != "" {
		if err = s.savePrompt(ctx, tx, i.PromptHash, i.Prompt); err != nil {
			return err
		}
		if _, err = s.indexPrompt(ctx, tx, i.RunID, i.PromptHash); err != nil {
			return err
		}
	}
	b, err := readBudget(ctx, tx, i.RunID)
	if err != nil {
		return err
	}
	if err = b.Check(); err != nil {
		return err
	}
	if i.Cap > 0 {
		if err = i.checkCap(ctx, tx, at); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) EndInvocation(ctx context.Context, i Invocation) error {
	denials, err := s.denials(i.Denials)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE invocations SET finished_at=?,outcome=?,cost_usd=?,cost_known=?,input_tokens=?,output_tokens=?,
 cost_estimated=?,cache_read=?,session_id=?,turns=?,detail=?,denials=?
 WHERE run_id=? AND seq=? AND branch_index=? AND outcome='running'`, now(), i.Outcome, i.Cost, i.Known, i.Input, i.Output,
		i.Estimated, i.CacheRead, i.SessionID, i.Turns, s.detail(i.Detail), denials, i.RunID, i.Seq, i.Branch)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return fmt.Errorf("missing invocation")
	}
	if i.PullID != 0 {
		if _, err = tx.ExecContext(ctx, "UPDATE arm_pulls SET cost_usd=? WHERE id=? AND run_id=?", i.Cost, i.PullID, i.RunID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Invocations(ctx context.Context, run string) ([]Invocation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT run_id,seq,branch_index,step,agent,harness,model,prompt_sha256,agent_sha256,coalesce(pull_id,0),reward_mode,started_at,finished_at,outcome,cost_usd,cost_known,input_tokens,output_tokens,
 cost_estimated,cache_read,session_id,turns,detail,denials
 FROM invocations WHERE run_id=? ORDER BY seq,started_at,branch_index`, run)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Invocation{}
	for rows.Next() {
		var i Invocation
		var denials string
		if err = rows.Scan(&i.RunID, &i.Seq, &i.Branch, &i.Step, &i.Agent, &i.Harness, &i.Model, &i.PromptHash, &i.AgentHash, &i.PullID, &i.RewardMode, &i.Started, &i.Finished, &i.Outcome, &i.Cost, &i.Known, &i.Input, &i.Output,
			&i.Estimated, &i.CacheRead, &i.SessionID, &i.Turns, &i.Detail, &denials); err != nil {
			return nil, err
		}
		if denials != "" {
			if err = json.Unmarshal([]byte(denials), &i.Denials); err != nil {
				return nil, fmt.Errorf("denials of call %d in run %s: %w", i.Seq, i.RunID, err)
			}
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

func (i Invocation) Duration(at time.Time) time.Duration { return elapsed(i.Started, i.Finished, at) }

// elapsed is how long something took, or has taken by at if it hasn't ended.
func elapsed(started, finished string, at time.Time) time.Duration {
	start, _ := time.Parse(ts, started)
	if finished != "" {
		at, _ = time.Parse(ts, finished)
	}
	return at.Sub(start)
}
