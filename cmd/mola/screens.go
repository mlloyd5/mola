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
	"github.com/mlloyd5/mola/internal/store"
)

func (s *snapshot) add(key, label, detail string) *entry {
	s.rows = append(s.rows, entry{key: key, label: label, detail: detail})
	return &s.rows[len(s.rows)-1]
}

func (s *snapshot) read(ctx context.Context, e *engine.Engine) error {
	db := e.Store
	if s.run != "" {
		return s.timeline(ctx, e)
	}
	switch s.tab {
	case tabAttention:
		s.attention(ctx)
	case tabWork:
		s.work()
	case tabPlans:
		s.plans()
	case tabLive:
		active, err := db.Active(ctx)
		if err != nil {
			return err
		}
		for _, a := range active {
			if err := s.live(ctx, e, a); err != nil {
				return err
			}
		}
	case tabFlows:
		active, err := db.Active(ctx)
		if err != nil {
			return err
		}
		for _, name := range slices.Sorted(maps.Keys(e.Project.Flows)) {
			f := e.Project.Flows[name]
			row := s.add(name, fmt.Sprintf("%s   ·   %s   → %s", name, f.Trigger.Type, f.Start), f.Description)
			row.actions = flowAction(e, s.projectName(e), name, s.tickets(e))
			row.about = append([]string{name, "", f.Description, ""}, preview(e.Project, name)...)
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
				row := s.add(name+"/"+st.ID, fmt.Sprintf("%s %-17s %-9s → %s", marker, st.ID, st.Kind, strings.Join(edges, "  /  ")), name+" · "+st.Agent)
				row.level, row.about = 1, append([]string{name + "/" + st.ID, ""}, append(stepText(e.Project, st), hookText(e.Project, f, st.ID)...)...)
			}
		}
	case tabRuns:
		runs, err := db.ListRuns(ctx, "", 40)
		if err != nil {
			return err
		}
		for _, r := range runs {
			end, detail := s.at, "mola show "+r.ID+"  ·  mola calls "+r.ID
			if r.FinishedAt != nil {
				end = *r.FinishedAt
			}
			if r.Error != "" {
				detail = db.Secrets.Redact(r.Error)
			}
			row := s.add(r.ID, fmt.Sprintf("%-16s %-9s %-9s %s", r.Flow, r.Status, plural(r.Steps, "step"), r.ID), detail)
			row.run, row.word, row.more = r.ID, r.Status, runEvidence(e, r.ID)
			row.tail = spent(clock(end.Sub(r.StartedAt)), r.CostUSD, r.FinishedAt != nil)
			if r.FinishedAt == nil {
				row.fresh = s.at.Format(time.TimeOnly)
			}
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
			row := s.add(fmt.Sprint(i.ID), fmt.Sprintf("#%-5d %-16s %-9s %s", i.ID, i.Flow, i.State, i.EventID), detail)
			row.word, row.about = i.State, []string{fmt.Sprintf("Delivery #%d to %s", i.ID, i.Flow), "", "event " + i.EventID, "state " + i.State, detail}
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
			s.add(x.Name, fmt.Sprintf("%s   g%d    best %s   %s", x.Name, x.Generation, baseline, x.Accepted), x.Flow+"/"+x.Step+" · "+x.Base).names = x.Name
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
				row := &s.rows[len(s.rows)-1]
				row.candidate, row.level, row.word, row.about = c, 1, state, candidateText(c, state)
				if state == "winner" && c.Score != nil && c.Patch != "" {
					row.actions = []action{promote(e, c)}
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
				s.add(name+"/"+arm.Arm, fmt.Sprintf("%-14s %-14s %d pulls   mean %.3f   pending %d", name, arm.Arm, arm.Pulls, arm.Mean(), sums[i].Pending), a.PoolStrategy()+" · reward: "+a.PoolReward()+" · reported costs only").tail = fmt.Sprintf("$%.4f", sums[i].CostUSD)
			}
		}
	}
	return nil
}

// live adds an unfinished run and the calls of its step.
func (s *snapshot) live(ctx context.Context, e *engine.Engine, a store.Activity) error {
	db, step := e.Store, "starting"
	if a.Seq > 0 {
		step = fmt.Sprintf("#%d %s", a.Seq, a.Step)
		if a.Visit > 1 {
			step += fmt.Sprintf(" ×%d", a.Visit)
		}
	}
	calls, err := db.Invocations(ctx, a.RunID)
	if err != nil {
		return err
	}
	row := s.add(a.RunID, fmt.Sprintf("%-16s %-9s %-16s %s", a.Flow, a.State, step, a.RunID), liveDetail(a, s.at))
	row.run, row.word, row.more, row.fresh = a.RunID, a.State, runEvidence(e, a.RunID), s.at.Format(time.TimeOnly)
	row.tail = spent(s.at.Sub(a.StartedAt).Round(time.Second), a.CostUSD, !slices.ContainsFunc(calls, func(i store.Invocation) bool { return !i.Known }))
	switch a.State {
	case "running", "finishing":
		row.actions = []action{stopRun(db, s.projectName(e), a.Flow, a.RunID)}
	case "stopping":
		row.cannot = []noKey{{"s", "stop", "it was asked to already"}}
	case "stale":
		row.cannot = []noKey{{"s", "stop", "its worker is silent, so nothing would hear it; Attention has what can be done"}}
	default:
		row.cannot = []noKey{{"s", "stop", "its first step hasn't begun"}}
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
		row := s.add(a.RunID+role, fmt.Sprintf("  └ %-10s %-14s %s", role, i.Agent, i.Outcome), i.Harness+" "+i.Model)
		row.run, row.level, row.word = a.RunID, 1, i.Outcome
		row.tail = spent(i.Duration(s.at).Round(time.Second), i.Cost, i.Known)
	}
	return nil
}

func liveDetail(a store.Activity, at time.Time) string {
	out := plural(a.Completed, "completed step")
	if a.Kind != "" {
		out += " · now a " + a.Kind + " step"
	}
	if !a.Heartbeat.IsZero() {
		out += " · last heartbeat " + clock(at.Sub(a.Heartbeat).Truncate(time.Second)).String() + " ago"
	}
	return out
}

func candidateText(c *store.Candidate, state string) []string {
	out := []string{c.Attempt, "", state + " · agent " + c.Agent + " · run " + c.RunID}
	if c.Error != "" {
		out = append(out, "error: "+c.Error)
	}
	out = append(out, "branch "+c.Branch, "patch SHA-256 "+c.PatchSHA256)
	if c.Output != "" {
		out = append(append(out, "", "Output"), strings.Split(truncate(c.Output, 4000), "\n")...)
	}
	return out
}

// tickets are those of e's project, or nil if they have not been read.
func (s *snapshot) tickets(e *engine.Engine) []routeRow {
	if s.board != nil {
		for _, p := range s.sites {
			if eng, _ := p.engine(); eng == e {
				return s.board.sites[p].rows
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
