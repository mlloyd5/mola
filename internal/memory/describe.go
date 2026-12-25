package memory

import (
	"context"
	"fmt"
	"strings"
)

// Table is what describe says about one view or search index.
type Table struct {
	Name     string
	Columns  []string
	About    string
	Rows     int
	From, To string // times of the oldest and newest row; empty for an index
}

// Describe lists the views and indexes with their sizes.
func (m *Memory) Describe(ctx context.Context) ([]Table, error) {
	var out []Table
	for _, v := range views {
		t := Table{Name: v.name, Columns: strings.Split(v.columns, ","), About: v.about}
		q := fmt.Sprintf("SELECT count(*),coalesce(min(%[1]s),''),coalesce(max(%[1]s),'') FROM %[2]s", v.time, v.name)
		if err := m.conn.QueryRowContext(ctx, q).Scan(&t.Rows, &t.From, &t.To); err != nil {
			return nil, fmt.Errorf("describe %s: %w", v.name, err)
		}
		out = append(out, t)
	}
	for _, x := range indexes {
		t := Table{Name: x.name, Columns: strings.Split(x.columns, ","), About: x.about}
		if err := m.conn.QueryRowContext(ctx, "SELECT count(*) FROM "+x.name).Scan(&t.Rows); err != nil {
			return nil, fmt.Errorf("describe %s: %w", x.name, err)
		}
		out = append(out, t)
	}
	return out, nil
}

// Examples go from coarse to fine: find the runs, then read a part of one.
var Examples = []struct{ About, SQL string }{
	{"which flows fail, and how often", "SELECT flow, status, count(*) n, max(started_at) latest FROM runs GROUP BY flow, status ORDER BY n DESC"},
	{"why the latest failures happened", "SELECT run_id, seq, step, substr(error,1,200) error FROM steps WHERE error!='' ORDER BY started_at DESC LIMIT 20"},
	{"every attempt at one ticket", "SELECT run_id, flow, status, steps, cost_usd, started_at FROM runs WHERE ticket_id='t-8k2p' ORDER BY started_at"},
	{"where a word appears, best first", "SELECT kind, run_id, seq, step, at, snippet(run_search,-1,'','','…',20) text FROM run_search WHERE run_search MATCH 'NEAR(parser timeout)' ORDER BY rank LIMIT 20"},
	{"what reviewers found that nobody has decided on", "SELECT finding_id, severity, status, title, file, line_start, run_id FROM findings WHERE status IN ('candidate','reproduced') ORDER BY at DESC LIMIT 20"},
	{"part of one output", "SELECT substr(output,1,4000) output, length(output) chars FROM steps WHERE run_id='20260101-000000-ab12cd' AND seq=3"},
	{"what an agent was asked", "SELECT p.text FROM calls c JOIN prompts p USING(prompt_sha256) WHERE c.run_id='20260101-000000-ab12cd' AND c.seq=3"},
}
