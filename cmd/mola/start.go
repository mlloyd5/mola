package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
)

// pick is a ticket to start, as the operator saw it.
type pick struct {
	site     *site
	eng      *engine.Engine
	id, rev  string
	approves bool // starting it approves its text
}

func pickOf(p *site, eng *engine.Engine, r routeRow) pick {
	return pick{p, eng, r.Ticket, r.eid, r.approvable(eng.Project.Tickets.ApproveLabel)}
}

// startTicket approves a ticket if it needs that and starts a worker for it
// alone, like mola ticket start.
func startTicket(eng *engine.Engine, p *site, r routeRow) action {
	a := startPicks([]pick{pickOf(p, eng, r)}, nil)
	a.judges = a.starts[0].approves
	return a
}

// startPicks starts several tickets with one worker for each of their flows.
// aside says which others were not chosen, and why.
func startPicks(picks []pick, aside []string) action {
	return action{key: "n", verb: "start", kind: "start", tickets: true, starts: picks, list: aside, prepare: prepareStart,
		about: "in the background, after showing what would run"}
}

// kick is what to start in one project.
type kick struct {
	operator
	rows []routeRow
}

// prepareStart reads the items' tickets again and asks with the same text as
// mola ticket start.
func prepareStart(ctx context.Context, items []item) (*prompt, error) {
	var kicks []*kick
	var buf strings.Builder
	var aside []string
	work := map[*engine.Engine]map[string]routeRow{}
	of := map[*engine.Engine]*kick{}
	for _, it := range items {
		for _, p := range it.starts {
			k := of[p.eng]
			if k == nil {
				k = &kick{operator: operator{p: p.eng.Project, out: &buf, errOut: &buf, site: p.site.name}}
				rows, err := k.work(ctx)
				if err != nil {
					return nil, err
				}
				kicks, of[p.eng], work[p.eng] = append(kicks, k), k, rows
			}
			r, err := k.chosen(work[p.eng], p)
			if err != nil {
				return nil, err
			}
			// A plan's heading and one of its tasks can both be marked.
			if !slices.ContainsFunc(k.rows, func(had routeRow) bool { return had.Ticket == r.Ticket }) {
				k.rows = append(k.rows, r)
			}
		}
		aside = append(aside, it.list...)
	}
	for _, k := range kicks {
		if err := fresh(k.p, k.from(), flowsOf(k.rows)...); err != nil {
			return nil, err
		}
	}
	approve, start, workers := 0, 0, 0
	for _, k := range kicks {
		if len(kicks) > 1 {
			k.printf("In %s\n", displayName(k.site))
		}
		for _, r := range k.rows {
			k.introduce(r)
		}
	}
	for _, l := range aside {
		fmt.Fprintln(&buf, l)
	}
	for _, k := range kicks {
		if err := k.show(ctx, k.rows, nil); err != nil {
			return nil, err
		}
		approve, start, workers = approve+k.unapproved(k.rows), start+len(k.rows), workers+len(flowsOf(k.rows))
	}
	q := startQuestion(approve, start, 0)
	if workers == 1 {
		q += " Starts 1 worker, which keeps going if you quit."
	} else {
		q += fmt.Sprintf(" Starts %d workers, one per flow, that keep going if you quit.", workers)
	}
	return &prompt{ask: q, list: strings.Split(strings.TrimSpace(buf.String()), "\n"),
		carry: func(ctx context.Context) decision { return carryKicks(ctx, kicks, items) }}, nil
}

// chosen is p's ticket now, provided it can start and still reads as it did.
func (o operator) chosen(rows map[string]routeRow, p pick) (routeRow, error) {
	r, ok := rows[p.id]
	switch {
	case !ok:
		return r, fmt.Errorf("%s has been closed", p.id)
	case !r.startable():
		return r, fmt.Errorf("%s can't start: %s", p.id, o.held(r, r.blocked))
	case r.eid != p.rev:
		return r, fmt.Errorf("%s changed just now; look at it again, then start it", p.id)
	}
	return r, nil
}

// carryKicks starts everything that was agreed to and says how it began.
func carryKicks(ctx context.Context, kicks []*kick, items []item) decision {
	var jobs []*job
	var errs []error
	failed := map[string]bool{} // project, ticket
	for _, k := range kicks {
		js, refused, err := k.begin(ctx, k.rows, nil)
		if err != nil {
			errs = append(errs, err)
		}
		for _, r := range refused {
			errs = append(errs, r.err)
			failed[k.site+"\x00"+r.ticket] = true
		}
		await(js)
		for _, j := range js {
			for _, r := range k.rows {
				if j.err != nil && r.Decision.Flow == j.action.worker {
					failed[k.site+"\x00"+r.Ticket] = true
				}
			}
		}
		jobs = append(jobs, js...)
	}
	d := decision{tickets: true, failed: map[string]mark{}}
	var parts []string
	if len(errs) > 0 {
		parts = append(parts, strings.ReplaceAll(errors.Join(errs...).Error(), "\n", "; "))
	}
	if len(jobs) > 0 {
		parts = append(parts, startMessage(jobs))
	}
	d.message = strings.Join(parts, " · ")
	for _, it := range items {
		for _, p := range it.starts {
			if failed[p.site.name+"\x00"+p.id] {
				d.failed[it.key] = it.mark
			} else {
				d.done = append(d.done, ticketKey(p.site, p.id))
			}
		}
	}
	return d
}

// offerStop adds s for the run that a is about, or why it can't be stopped. A
// run that has just been created has no activity yet.
func (e *entry) offerStop(db *store.Store, project string, a store.Activity) {
	why := "its first step hasn't begun"
	switch a.State {
	case "running", "finishing":
		e.actions = append(e.actions, stopRun(db, project, a.Flow, a.RunID))
		return
	case store.Stopping:
		why = "it was asked to already"
	case "stale":
		why = "its worker is silent, so nothing would hear it; Attention has what can be done"
	}
	e.cannot = append(e.cannot, noKey{"s", "stop", why})
}

// cmdStop asks the worker of a run to stop it, like s on the dashboard.
func cmdStop(ctx context.Context, st *store.Store, args []string, out io.Writer) error {
	pos, err := plainArgs(args, 1, 1, "stop <run-id>")
	if err != nil {
		return err
	}
	if err := operatorOnly("stop"); err != nil {
		return err
	}
	r, err := lookupRun(ctx, st, pos[0])
	if err != nil {
		return err
	}
	active, err := st.Active(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(active, func(a store.Activity) bool { return a.RunID == r.ID })
	if i < 0 {
		return fmt.Errorf("run %s isn't running any more; mola show %s says how it ended", r.ID, r.ID)
	}
	switch state := active[i].State; state {
	case "unverified", "stale":
		_, end, err := giveUp(ctx, st, r)
		switch {
		case err != nil:
			return err
		case end != "":
			return fmt.Errorf("the worker of run %s is silent, so nothing would hear it; once you are sure that it has stopped, %s ends the run", r.ID, end)
		case state == "stale":
			return fmt.Errorf("the worker of run %s is silent, so nothing would hear it; try again in a minute", r.ID)
		}
		return fmt.Errorf("run %s can't be stopped yet, because its first step hasn't begun; try again in a moment", r.ID)
	case store.Stopping:
		_, err = fmt.Fprintf(out, "run %s was asked to stop already; it does within %s\n", r.ID, store.HeartbeatInterval)
		return err
	}
	if err := st.RequestStop(ctx, r.ID); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "asked run %s to stop; it does within %s\n", r.ID, store.HeartbeatInterval)
	return err
}

// stopRun asks the worker of a run to stop that run alone.
func stopRun(db *store.Store, project, flow, id string) action {
	return action{key: "s", verb: "stop", tickets: true, about: "this run, and nothing else its worker does",
		ask:  "Stop run " + id + " of " + flow + "? Its agent is stopped within " + store.HeartbeatInterval.String() + ". The run ends failed and waits for you on Attention, with its ticket if it has one.",
		does: "stop this run of " + flow + " in " + project,
		run: func(ctx context.Context) (string, error) {
			return "Asked run " + id + " to stop; it does within " + store.HeartbeatInterval.String(), db.RequestStop(ctx, id)
		}}
}
