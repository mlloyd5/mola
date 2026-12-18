package main

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/engine"
)

func (s *snapshot) add(key, label, detail string) {
	s.rows = append(s.rows, entry{key: key, label: label, detail: detail})
}

func (s *snapshot) read(ctx context.Context, e *engine.Engine) error {
	db := e.Store
	if s.run != "" {
		return s.timeline(ctx, db)
	}
	switch s.tab {
	case tabAttention:
		s.attention(ctx)
	case tabWork:
		s.work()
	case tabLive:
		active, err := db.Active(ctx)
		if err != nil {
			return err
		}
		for _, a := range active {
			s.add(a.RunID, fmt.Sprintf("%-16s %-11s %s  #%d %s ×%d   %v   $%.4f", a.Flow, a.State, a.RunID, a.Seq, a.Step, a.Visit, s.at.Sub(a.StartedAt).Round(time.Second), a.CostUSD), fmt.Sprintf("%d completed steps · reported cost · %s", a.Completed, a.Kind))
			s.rows[len(s.rows)-1].run = a.RunID
			calls, err := db.Invocations(ctx, a.RunID)
			if err != nil {
				return err
			}
			for _, i := range calls {
				if i.Seq != a.Seq {
					continue
				}
				role := "worker"
				if i.Branch >= 0 {
					role = fmt.Sprintf("branch %d", i.Branch)
				} else if i.Branch == -2 {
					role = "judge"
				}
				cost := fmt.Sprintf("$%.4f", i.Cost)
				if !i.Known {
					cost += " + ?"
				}
				s.add(a.RunID+role, fmt.Sprintf("  └ %-10s %-14s %-10s %v  %s", role, i.Agent, i.Outcome, i.Duration(s.at).Round(time.Second), cost), i.Harness+" "+i.Model)
				s.rows[len(s.rows)-1].run = a.RunID
			}
		}
	case tabFlows:
		active, err := db.Active(ctx)
		if err != nil {
			return err
		}
		for _, name := range slices.Sorted(maps.Keys(e.Project.Flows)) {
			f := e.Project.Flows[name]
			s.add(name, fmt.Sprintf("%s   ·   %s   → %s", name, f.Trigger.Type, f.Start), f.Description)
			s.rows[len(s.rows)-1].actions = flowAction(e, s.projectName(e), name)
			for _, st := range f.Steps {
				var edges []string
				for _, edge := range [][2]string{{"", st.Next}, {"then ", st.Then}, {"else ", st.Else}, {"regress ", st.Regress}, {"plateau ", st.Plateau}} {
					if edge[1] != "" {
						edges = append(edges, edge[0]+edge[1])
					}
				}
				if len(edges) == 0 {
					edges = []string{"done"}
				}
				marker := "  ├"
				for _, a := range active {
					if a.Flow == name && a.Step == st.ID {
						marker = "  ●"
						break
					}
				}
				s.add(name+"/"+st.ID, fmt.Sprintf("%s %-17s %-9s → %s", marker, st.ID, st.Kind, strings.Join(edges, "  /  ")), name+" · "+st.Agent)
			}
		}
	case tabRuns:
		runs, err := db.ListRuns(ctx, "", 40)
		if err != nil {
			return err
		}
		for _, r := range runs {
			s.add(r.ID, fmt.Sprintf("%-16s %-11s %s   %d steps   $%.4f", r.Flow, r.Status, r.ID, r.Steps, r.CostUSD), "mola show "+r.ID+"  ·  mola calls "+r.ID)
			s.rows[len(s.rows)-1].run = r.ID
		}
	case tabInbox:
		items, err := db.Inbox(ctx)
		if err != nil {
			return err
		}
		for _, i := range items {
			detail := fmt.Sprintf("attempt %d · %s", i.Attempts, i.RunID)
			if i.State == "quarantined" {
				detail = fmt.Sprintf("Unusable payload · ack only: mola inbox ack %d", i.ID)
			} else if i.State == "review" {
				detail = fmt.Sprintf("Stop worker and check effects first: mola inbox ack|retry %d · %s", i.ID, i.RunID)
			}
			s.add(fmt.Sprint(i.ID), fmt.Sprintf("#%-5d %-16s %-9s %s", i.ID, i.Flow, i.State, i.EventID), detail)
		}
	case tabExperiments:
		xs, err := db.Experiments(ctx)
		if err != nil {
			return err
		}
		for _, x := range xs {
			baseline := "unmeasured"
			if x.Score != nil {
				baseline = fmt.Sprintf("%g", *x.Score)
			}
			s.add(x.Name, fmt.Sprintf("%s   g%d    best %s   %s", x.Name, x.Generation, baseline, x.Accepted), x.Flow+"/"+x.Step+" · "+x.Base)
			rows, err := db.RecentCandidates(ctx, x.Name, 20)
			if err != nil {
				return err
			}
			for i := range rows {
				c := &rows[i]
				state := "candidate"
				switch {
				case c.Error != "":
					state = "failed"
				case c.Attempt == x.Accepted:
					state = "accepted"
				case c.PromotedAt != "":
					state = "prior"
				case c.Generation != x.Generation:
					state = "stale"
				case c.Winner:
					state = "winner"
				}
				score := "—"
				if c.Score != nil {
					score = fmt.Sprintf("%g", *c.Score)
				}
				if c.VerifiedScore != nil {
					score += fmt.Sprintf(" → %g", *c.VerifiedScore)
				}
				s.add(c.Attempt, fmt.Sprintf("  └ %-10s %-14s %s   %s", state, c.Agent, score, c.Attempt), c.Branch+" · "+c.PatchSHA256)
				s.rows[len(s.rows)-1].candidate = c
				if state == "winner" && c.Score != nil && c.Patch != "" {
					s.rows[len(s.rows)-1].actions = []action{promote(e, c)}
				}
			}
		}
	case tabPools:
		for _, name := range slices.Sorted(maps.Keys(e.Project.Agents)) {
			a := e.Project.Agents[name]
			if !a.IsPool() {
				continue
			}
			stats, sums, err := e.PoolStats(ctx, name)
			if err != nil {
				return err
			}
			for i, arm := range stats {
				s.add(name+"/"+arm.Arm, fmt.Sprintf("%-14s %-14s %d pulls   mean %.3f   pending %d   $%.4f", name, arm.Arm, arm.Pulls, arm.Mean(), sums[i].Pending, sums[i].CostUSD), a.PoolStrategy()+" · reward: "+a.PoolReward()+" · reported costs only")
			}
		}
	}
	return nil
}

func (s *snapshot) projectName(e *engine.Engine) string {
	for _, p := range s.sites {
		if eng, _ := p.engine(); eng == e {
			return p.name
		}
	}
	return filepath.Base(e.Project.Dir)
}
