package store

import (
	"context"
	"time"
)

// Timeline omits event bodies, prompt and judge text and file paths. A
// completed call may still be waiting on scoring or the rest of the step.
type Observation struct {
	Seq                              int
	Step, Kind, Status, Agent, Model string
	Branch                           int
	Started, Finished                time.Time
	Cost                             float64
	Known, Winner                    bool
	Score                            *float64
}

func (s *Store) Timeline(ctx context.Context, id string) ([]Observation, error) {
	rows, err := s.db.QueryContext(ctx, `
 SELECT * FROM (
 SELECT seq,step,kind,status,'','',-3,started_at,finished_at,cost_usd,
 NOT EXISTS(SELECT 1 FROM invocations i WHERE i.run_id=s.run_id AND i.seq=s.seq AND NOT i.cost_known),0,score
 FROM steps s WHERE run_id=?
 UNION ALL
 SELECT seq,step,kind,'active','','',-3,started_at,'',0,0,0,NULL
 FROM run_activity a WHERE run_id=? AND NOT EXISTS(SELECT 1 FROM steps WHERE run_id=a.run_id AND seq=a.seq)
 UNION ALL
 SELECT i.seq,i.step,'call',i.outcome,i.agent,i.model,i.branch_index,i.started_at,i.finished_at,i.cost_usd,i.cost_known,
 coalesce(c.winner,0),c.score
 FROM invocations i LEFT JOIN candidates c USING(run_id,seq,branch_index) WHERE i.run_id=?
 ) ORDER BY seq,kind='call',started_at,7`, id, id, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Observation
	for rows.Next() {
		var o Observation
		var start, finish string
		if err := rows.Scan(&o.Seq, &o.Step, &o.Kind, &o.Status, &o.Agent, &o.Model, &o.Branch, &start, &finish, &o.Cost, &o.Known, &o.Winner, &o.Score); err != nil {
			return nil, err
		}
		o.Started, _ = time.Parse(ts, start)
		o.Finished, _ = time.Parse(ts, finish)
		out = append(out, o)
	}
	return out, rows.Err()
}
