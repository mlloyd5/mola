package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/server"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
	"github.com/mlloyd5/mola/internal/trigger"
)

// work reads where every ticket that isn't closed stands, by ID. It creates
// no state.
func (o operator) work(ctx context.Context) (map[string]routeRow, error) {
	st, err := openExisting(o.p)
	if err != nil {
		return nil, err
	}
	var verdicts ticket.Verdicts
	if st != nil {
		defer st.Close()
		verdicts = server.Verdicts(st)
	}
	rows, err := ticketRows(ctx, o.p, verdicts, workStatuses...)
	if err != nil {
		return nil, err
	}
	if st != nil {
		if err := addDeliveries(ctx, st, rows); err != nil {
			return nil, err
		}
		addRuns(ctx, st, rows)
		if err := addLost(ctx, st, rows); err != nil {
			return nil, err
		}
		addRefused(ctx, o.p, st, rows)
		if err := new(site).addEnds(ctx, st, rows); err != nil {
			return nil, err
		}
	}
	return byTicket(rows), nil
}

func byTicket(rows []routeRow) map[string]routeRow {
	out := map[string]routeRow{}
	for _, r := range rows {
		out[r.Ticket] = r
	}
	return out
}

// addLost notes the runs that were cut short, and what the operator has to
// resolve to be done with them.
func addLost(ctx context.Context, st *store.Store, rows []routeRow) error {
	if !slices.ContainsFunc(rows, func(r routeRow) bool { return r.run != nil }) {
		return nil
	}
	left := map[string]int64{} // by run
	items, err := st.Inbox(ctx)
	if err != nil {
		return err
	}
	for _, d := range items {
		if d.State == "review" && d.RunID != "" {
			left[d.RunID] = d.ID
		}
	}
	for i, r := range rows {
		if r.run == nil {
			continue
		}
		delivery, end, err := giveUp(ctx, st, r.run)
		if err != nil {
			return err
		}
		rows[i].giveUp, rows[i].lost = end, max(delivery, left[r.run.ID])
	}
	return nil
}

// giveUp is the command that ends run if its worker is gone, or "", and the
// delivery it resolves, if any. Until then the run counts as working, and
// nothing else would ever end it.
func giveUp(ctx context.Context, st *store.Store, run *store.Run) (delivery int64, command string, err error) {
	delivery, gone, err := st.Interrupted(ctx, run.ID)
	switch {
	case err != nil || !gone:
		return 0, "", err
	case delivery == 0:
		return 0, "mola reconcile " + run.ID, nil
	}
	return delivery, fmt.Sprintf("mola inbox ack %d", delivery), nil
}

// blockers lists the open tickets that t waits for, by the names in keys if
// they have one, or says until when it is deferred.
func blockers(ctx context.Context, s *ticketdb.Store, t ticketdb.Ticket, keys map[string]string) (string, error) {
	var open []string
	for _, l := range t.Links {
		if l.Kind != ticketdb.WaitsFor {
			continue
		}
		other, err := s.Get(ctx, l.Other)
		if err != nil {
			return "", err
		}
		if other.Status != ticketdb.StatusClosed {
			name := keys[other.ID]
			if name == "" {
				name = other.ID
			}
			open = append(open, name)
		}
	}
	slices.Sort(open)
	if until, err := time.Parse(time.RFC3339, t.DeferUntil); err == nil && until.After(time.Now()) {
		open = append(open, "deferred until "+until.Local().Format("Jan 02 15:04"))
	} else if t.Status == ticketdb.StatusDeferred {
		open = append(open, "deferred")
	}
	return strings.Join(open, ", "), nil
}

// startable reports whether a worker for r's flow would run it now, once it is
// approved.
func (r routeRow) startable() bool {
	switch r.state() {
	case workRouted, workUnapproved:
		return true
	case workQueued:
		return r.Delivery.State == "queued"
	}
	return false
}

// approvable reports whether r is unapproved for the flow it goes to, which
// for a blocked ticket its state doesn't say.
func (r routeRow) approvable(label string) bool {
	return r.t.Status == ticketdb.StatusOpen && r.t.Assignee == "" && r.Decision.Flow != "" && r.Decision.State != ticket.Triaging &&
		(!slices.Contains(r.t.Labels, label) || r.t.ApprovedFlow != r.Decision.Flow)
}

// held says why r can't start and what to do about it, or "" if it can.
func (o operator) held(r routeRow, blocked string) string {
	id := r.Ticket
	if r.giveUp != "" && r.t.Assignee != "" {
		// Queued again, the delivery would be dropped: its ticket is taken.
		return fmt.Sprintf("run %s was interrupted; once it has stopped, %s ends it, and then %s", r.run.ID, r.giveUp, o.takeBack(r))
	}
	if d := r.Delivery; d != nil {
		state := d.State
		if r.giveUp != "" {
			state = "review" // the flow's next poll will say so too
		}
		switch state {
		case "review":
			if d.RunID == "" {
				return fmt.Sprintf("workers took it %d times and never started a run; mola inbox retry %d queues it again", d.Attempts, d.ID)
			}
			return fmt.Sprintf("run %s was interrupted; once it has stopped, mola inbox retry %d runs it again and mola inbox ack %d gives it up", d.RunID, d.ID, d.ID)
		case "quarantined":
			return fmt.Sprintf("its text looks like it holds a secret, so no run gets it; edit the ticket, and mola inbox ack %d", d.ID)
		case "claimed":
			return "a worker has just taken it"
		}
	}
	switch r.state() {
	case workRunning:
		return "run " + r.run.ID + " is working on it; mola status -watch follows it"
	case workReview:
		return fmt.Sprintf("%s; check it with mola show %s, then %s", r.finished(), r.run.ID, o.accept(r))
	case workFailed:
		how := fmt.Sprintf("mola ticket note %s \"what to do better\" lets it start again", id)
		switch {
		case r.refused != "":
			how = o.spent(r)
		case r.t.Status == ticketdb.StatusInProgress:
			how = fmt.Sprintf("mola ticket release %s lets it start again", id)
		}
		return fmt.Sprintf("run %s: %s, see mola show %s; %s", r.run.Status, errorText(r.run), r.run.ID, how)
	case workInProgress:
		return "assigned to " + displayName(r.t.Assignee) + "; mola ticket release " + id + " takes it back"
	case workQueued:
		if r.Delivery.State != "queued" {
			return displayName(r.why())
		}
	case workSpent:
		return o.spent(r)
	case workUnrouted:
		return "no route in mola.yaml matches it; mola route " + id + " shows why"
	case workTriaging:
		return "the council has to judge it first; run mola triage " + id + ", then start it again"
	case workWaiting:
		switch {
		case r.Type == ticket.TypeEpic:
			return "an epic groups tickets and never runs; start the tickets in it"
		case blocked != "" && !strings.HasPrefix(blocked, "deferred"):
			return "waits for " + blocked
		case blocked != "":
			return blocked
		}
		return displayName(r.why())
	}
	return ""
}

// errorText is why a run ended badly, short enough for one line of a report. The
// file or reason that matters often comes last, after what Mola says about it.
func errorText(r *store.Run) string { return displayName(truncate(oneLine(r.Error), 300)) }

// spent says that r's flow won't run it again, and the ways on.
func (o operator) spent(r routeRow) string {
	return displayName(r.refused) + ", or close it: mola ticket close " + r.Ticket
}

// accept is the command that accepts the work of r's run.
func (o operator) accept(r routeRow) string {
	done := "mola ticket close " + r.Ticket
	if o.advances(r) {
		return "mola advance " + r.Ticket + " (or " + done + ")"
	}
	return done
}

// advances reports whether a run holds r's ticket and there is a stage after
// its own.
func (o operator) advances(r routeRow) bool {
	if len(o.p.Tickets.Stages) == 0 || r.t.Status != ticketdb.StatusInProgress {
		return false
	}
	_, _, _, err := nextStage(o.p, r.t, r.run)
	return err == nil
}

// takeBack says what to do with a ticket whose run was given up.
func (o operator) takeBack(r routeRow) string {
	again := "mola ticket release " + r.Ticket + " lets it start again"
	if o.advances(r) {
		again += ", or mola advance " + r.Ticket + " accepts what the run did"
	}
	return again
}

// refusal is a ticket that could not be approved.
type refusal struct {
	ticket string
	err    error
}

// begin approves the tickets in now that need it and starts one background
// worker for each of their flows, which runs only them. It approves those in
// later too and starts nothing for them. It asks nothing, and doesn't wait for
// the workers.
func (o operator) begin(ctx context.Context, now, later []routeRow) (jobs []*job, refused []refusal, err error) {
	if err := fresh(o.p, o.from(), flowsOf(slices.Concat(now, later))...); err != nil {
		return nil, nil, err
	}
	src, err := ticketdb.SourceFor(o.p)
	if err != nil {
		return nil, nil, err
	}
	defer src.Close()
	approve := func(r routeRow) bool {
		if !r.approvable(o.p.Tickets.ApproveLabel) {
			return true
		}
		// The guard is the revision and the flow that were shown.
		err := ticket.Approve(ctx, src, o.p, councilVerdicts(o.p), r.t, r.Decision)
		if err != nil {
			refused = append(refused, refusal{r.Ticket, fmt.Errorf("%s was not approved: %w", r.Ticket, err)})
		}
		return err == nil
	}
	var flows []string
	args := map[string][]string{}
	for _, r := range now {
		if !approve(r) {
			continue
		}
		flow := r.Decision.Flow
		if args[flow] == nil {
			flows = append(flows, flow)
		}
		args[flow] = append(args[flow], "-ticket", r.Ticket)
	}
	for _, r := range later {
		approve(r)
	}
	for _, flow := range flows {
		to := "a worker for " + flow
		if o.site != "" {
			to += " in " + o.site
		}
		w, err := launch(o.p, o.from(), append([]string{"poll", flow}, args[flow]...)...)
		jobs = append(jobs, &job{item: item{action: action{to: to, worker: flow}}, worker: w, err: err})
	}
	return jobs, refused, nil
}

// kickoff is begin on the command line: it says how each worker began.
func (o operator) kickoff(ctx context.Context, now, later []routeRow) error {
	jobs, refused, err := o.begin(ctx, now, later)
	if err != nil {
		return err
	}
	var failed []error
	for _, r := range refused {
		failed = append(failed, r.err)
	}
	await(jobs)
	for _, j := range jobs {
		if j.err != nil {
			failed = append(failed, errors.New(startMessage([]*job{j})))
			continue
		}
		o.printf("%s\n", displayName(startMessage([]*job{j})))
	}
	return errors.Join(failed...)
}

// busy says which of rows' flows are at work, since a flow runs one ticket at
// a time.
func (o operator) busy(ctx context.Context, rows []routeRow) error {
	st, err := openExisting(o.p)
	if st == nil {
		return err
	}
	defer st.Close()
	for _, flow := range flowsOf(rows) {
		d, err := st.Working(ctx, flow)
		if err != nil {
			return err
		}
		if d != nil {
			o.printf("%s is busy with %s and runs one ticket at a time; a ticket for it waits in its queue until mola serve or another start\n", flow, atWork(d))
		}
	}
	return nil
}

func atWork(d *store.Delivery) string {
	if d.RunID == "" {
		return displayName(d.EventID)
	}
	return "run " + d.RunID
}

func flowsOf(rows []routeRow) (flows []string) {
	for _, r := range rows {
		if !slices.Contains(flows, r.Decision.Flow) {
			flows = append(flows, r.Decision.Flow)
		}
	}
	return flows
}

// startQuestion says what a yes does.
func (o operator) startQuestion(now, later []routeRow) string {
	return startQuestion(o.unapproved(slices.Concat(now, later)), len(now), len(later))
}

// unapproved counts the rows that a start would approve.
func (o operator) unapproved(rows []routeRow) (n int) {
	for _, r := range rows {
		if r.approvable(o.p.Tickets.ApproveLabel) {
			n++
		}
	}
	return n
}

func startQuestion(approve, now, later int) string {
	var parts []string
	if approve > 0 {
		parts = append(parts, "approve "+countTickets(approve))
	}
	if now > 0 {
		parts = append(parts, "start "+countTickets(now)+" now")
	}
	if later > 0 {
		it := "it"
		if later > 1 {
			it = "them"
		}
		parts = append(parts, fmt.Sprintf("let mola serve start %s once nothing blocks %s", countTickets(later), it))
	}
	last := len(parts) - 1
	if last < 2 {
		return capitalize(strings.Join(parts, " and ")) + "?"
	}
	return capitalize(strings.Join(parts[:last], ", ")) + ", and " + parts[last] + "?"
}

// start approves one ticket if it needs that, and runs it.
func (c *ticketCmd) start(ctx context.Context, args []string) error {
	fs := newFlags("ticket start")
	dry := fs.Bool("dry-run", false, "show what would run, and start nothing")
	yes := fs.Bool("yes", false, "approve without asking")
	id, err := oneID(fs, args, "start <id> [-dry-run] [-yes]")
	if err != nil {
		return err
	}
	if err := operatorOnly("ticket start"); err != nil {
		return err
	}
	o := operator{p: c.p, in: c.in, out: c.out, errOut: c.errOut, tty: c.tty}
	s, err := c.one()
	if err != nil {
		return err
	}
	defer s.Close()
	t, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if t.Status == ticketdb.StatusClosed {
		return fmt.Errorf("%s is closed; mola ticket reopen %s opens it again", id, id)
	}
	blocked, err := blockers(ctx, s, t, nil)
	if err != nil {
		return err
	}
	rows, err := o.work(ctx)
	if err != nil {
		return err
	}
	r, ok := rows[id]
	if !ok {
		return fmt.Errorf("%s changed in the meantime; try again", id)
	}
	if !r.startable() {
		return fmt.Errorf("%s can't start: %s", id, o.held(r, blocked))
	}
	o.introduce(r)
	if t.CreatedBy != ticketdb.Operator.String() {
		o.printf("filed by %s; read it with mola ticket show %s\n", displayName(t.CreatedBy), id)
	}
	one := []routeRow{r}
	return o.launchShown(ctx, one, nil, *dry, *yes || !r.approvable(c.p.Tickets.ApproveLabel))
}

// introduce prints which ticket would start, and the flow its route picks.
func (o operator) introduce(r routeRow) {
	o.printf("%s  %s  → %s\n", r.Ticket, displayName(truncate(r.Title, 80)), r.Decision.Flow)
}

// show prints what would run: each flow with its limits, steps, agents and
// hooks, and which of them are at work.
func (o operator) show(ctx context.Context, now, later []routeRow) error {
	for _, flow := range flowsOf(slices.Concat(now, later)) {
		o.printf("\n%s\n", strings.Join(preview(o.p, flow), "\n"))
	}
	o.printf("\n")
	return o.busy(ctx, now)
}

// launchShown shows what would run, asks, and starts now. The answer covers
// later too, so its flows are shown as well.
func (o operator) launchShown(ctx context.Context, now, later []routeRow, dry, yes bool) error {
	if err := o.show(ctx, now, later); err != nil {
		return err
	}
	if dry {
		o.printf("dry run: nothing approved or started\n")
		return nil
	}
	if err := o.confirm(ctx, yes, o.startQuestion(now, later), "starting", "started"); err != nil {
		return err
	}
	return o.kickoff(ctx, now, later)
}

// cmdPoll runs what a flow's trigger has now: everything, or with -ticket only
// those tickets.
func cmdPoll(ctx context.Context, srv *server.Server, args []string) error {
	p, st := srv.Engine.Project, srv.Engine.Store
	fs := newFlags("poll")
	var ids multi
	fs.Var(&ids, "ticket", "run only this ticket (repeatable)")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if err := wantArgs(pos, 1, 1, "poll <flow> [-ticket ID]"); err != nil {
		return err
	}
	fl, err := flowNamed(p, pos[0])
	if err != nil {
		return err
	}
	if len(ids) > 0 && fl.Trigger.Type != config.TriggerTicket {
		return fmt.Errorf("flow %s has no ticket trigger, so -ticket means nothing to it", fl.Name)
	}
	var src ticket.Source
	if fl.Trigger.Type == config.TriggerTicket {
		if src, err = ticketdb.SourceFor(p); err != nil {
			return err
		}
		defer src.Close()
	}
	poller, err := trigger.For(p, fl, src, server.Verdicts(st))
	if err != nil {
		return err
	}
	if fl.Trigger.Type == config.TriggerCouncil {
		return fmt.Errorf("flow %s judges tickets for routes; use mola triage", fl.Name)
	}
	if poller == nil {
		return fmt.Errorf("flow %s has a manual trigger; use mola run", fl.Name)
	}
	var runs []*store.Run
	tickets, _ := poller.(*trigger.Tickets)
	if len(ids) > 0 {
		runs, err = srv.PollTickets(ctx, fl, tickets, ids)
	} else {
		runs, err = srv.PollOnce(ctx, fl, poller)
	}
	for _, r := range runs {
		printRunLine(r)
	}
	if err == nil && len(ids) > 0 {
		err = notRun(ctx, st, tickets, ids, runs)
	}
	if len(runs) > 0 {
		fmt.Println(tally(runs))
	} else if err == nil && len(ids) == 0 {
		fmt.Println(noEvents)
	}
	return err
}

// notRun says what became of each ticket that poll -ticket gave no run. One
// that waits behind the flow's current run is no error, and neither is one that
// mola serve ran first; one that a worker would not take is.
func notRun(ctx context.Context, st *store.Store, poller *trigger.Tickets, ids []string, runs []*store.Run) error {
	ran := map[string]bool{}
	for _, r := range runs {
		var data map[string]any
		if json.Unmarshal([]byte(r.Event), &data) == nil {
			id, _ := data[config.TicketField].(string)
			ran[id] = true
		}
	}
	o := newOperator(poller.Project, nil, os.Stdout, os.Stderr)
	rows, err := o.work(ctx)
	if err != nil {
		return err
	}
	working, err := st.Working(ctx, poller.Flow)
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		if ran[id] {
			continue
		}
		r, ok := rows[id]
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("%s didn't run: no open ticket has that ID", id))
		case r.Delivery != nil && r.Delivery.State == "queued" && r.Delivery.Flow == poller.Flow && working != nil:
			fmt.Printf("%s is queued behind %s; mola serve runs it after that, and so does mola ticket start %s\n", id, atWork(working), id)
		case r.giveUp != "":
			errs = append(errs, fmt.Errorf("%s didn't run: %s", id, o.held(r, "")))
		case r.state() == workReview && r.run.Flow == poller.Flow:
			fmt.Printf("%s ran already: run %s finished; check it with mola show %s\n", id, r.run.ID, r.run.ID)
		case r.state() == workRunning:
			fmt.Printf("%s is already running as run %s\n", id, r.run.ID)
		case r.Decision.Flow != "" && r.Decision.Flow != poller.Flow:
			errs = append(errs, fmt.Errorf("%s didn't run: it goes to %s, not %s", id, r.Decision.Flow, poller.Flow))
		default:
			errs = append(errs, fmt.Errorf("%s didn't run: it is %s: %s", id, r.state(), displayName(r.why())))
		}
	}
	return errors.Join(errs...)
}
