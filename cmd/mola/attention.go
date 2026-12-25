package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/server"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// action is an operator decision offered on a row. Every action asks first,
// and the operation itself must refuse if the item has moved on since.
type action struct {
	key, verb string
	ask       string // what y will do, as a question
	does      string // the same as one line of a list, after the row's name
	to        string // the run it leads to, counted above such a list
	also      string // what a question about several rows must say as well, since it leaves out ask
	stopped   bool   // safe only once the worker has stopped: ask that first
	tickets   bool   // changes tickets, so the board must be read again
	judges    bool   // depends on the ticket's text, so it must be the text last read
	run       func(context.Context) (string, error)
	// list is what y acts on when it is too long for the question. It opens
	// as text, and y waits until all of it has been on screen.
	list []string
	// A question with input also takes a line of text, labelled by input,
	// which respond gets instead of run.
	input   string
	respond func(context.Context, string) (string, error)
	// check runs as the text is typed: a note on how it will be read, or why
	// it can't be accepted.
	check func(string) (string, error)
	// An action with start launches a worker instead. Marked rows that name
	// the same one start it once.
	worker string
	start  func(text string) (*worker, error)
	// ready lists the tickets that worker would run now, marked or not.
	ready func() []item
}

// do carries out the action with what the operator typed, if it asked.
func (a action) do(ctx context.Context, text string) (string, error) {
	if a.input != "" {
		return a.respond(ctx, text)
	}
	return a.run(ctx)
}

const (
	failureAge   = 7 * 24 * time.Hour
	failureLimit = 50
)

// attention lists what needs an operator, most urgent kind first.
func (s *snapshot) attention(ctx context.Context) {
	byRank := make([][]entry, 8)
	put := func(rank int, kind string, p *site, what, age, detail string) *entry {
		eng, _ := p.engine()
		byRank[rank] = append(byRank[rank], entry{eng: eng, key: kind + p.dir + what,
			label: fmt.Sprintf("%-11s %-14s %-4s %s", kind, ansi.Truncate(p.name, 14, "…"), age, what), detail: detail})
		return &byRank[rank][len(byRank[rank])-1]
	}
	for _, p := range s.sites {
		eng, err := p.engine()
		if err != nil {
			put(0, "broken", p, "project does not load", "", err.Error())
			continue
		}
		if eng == nil {
			continue // still opening
		}
		if err := s.attentionFor(ctx, p, eng, put); err != nil {
			put(0, "broken", p, "could not read local state", "", eng.Store.Secrets.Redact(err.Error()))
		}
	}
	for _, rows := range byRank {
		s.rows = append(s.rows, rows...)
	}
}

func (s *snapshot) attentionFor(ctx context.Context, p *site, eng *engine.Engine, put func(int, string, *site, string, string, string) *entry) error {
	db := eng.Store
	items, err := db.Inbox(ctx)
	if err != nil {
		return err
	}
	for _, i := range items {
		what := fmt.Sprintf("%s #%d  %s", i.Flow, i.ID, i.EventID)
		ack := action{key: "a", verb: "ack", ask: fmt.Sprintf("Dismiss delivery #%d without running it again?", i.ID),
			does: "dismiss " + i.Flow + " in " + p.name + " without running it again", run: func(ctx context.Context) (string, error) {
				return fmt.Sprintf("Acknowledged #%d", i.ID), db.Resolve(ctx, i.ID, "ack")
			}}
		switch i.State {
		case "review":
			e := put(1, "interrupted", p, what, "", "Stop the worker and check its effects before choosing · "+i.RunID)
			e.run, e.title = i.RunID, fmt.Sprintf("#%d", i.ID)
			ack.ask, ack.stopped = fmt.Sprintf("Close #%d without running it again?", i.ID), true
			e.actions = []action{{key: "r", verb: "retry", stopped: true, ask: fmt.Sprintf("Run #%d again from the start?", i.ID),
				does: "run " + i.Flow + " in " + p.name + " again from the start", run: func(ctx context.Context) (string, error) {
					return fmt.Sprintf("Queued #%d for the next poll", i.ID), db.Resolve(ctx, i.ID, "retry")
				}}, ack}
		case "quarantined":
			e := put(1, "quarantined", p, what, "", "The payload could not be used safely; send a corrected event with a new ID")
			e.title, e.actions = fmt.Sprintf("#%d", i.ID), []action{ack}
		}
	}

	active, err := db.Active(ctx)
	if err != nil {
		return err
	}
	for _, a := range active {
		if a.State != "stale" {
			continue
		}
		e := put(2, "stale", p, fmt.Sprintf("%s  %s", a.Flow, a.RunID), age(s.at.Sub(a.StartedAt)), "No heartbeat: crashed, asleep or very busy. A triggered run moves to interrupted at the next poll")
		e.run = a.RunID
		e.actions = []action{{key: "m", verb: "mark failed", stopped: true, ask: "Mark manual run " + a.RunID + " failed?",
			does: "mark this run of " + a.Flow + " in " + p.name + " failed", run: func(ctx context.Context) (string, error) {
				return "Marked " + a.RunID + " failed", db.ReconcileManual(ctx, a.RunID)
			}}}
	}

	// A ticket still held by a failed run is shown as the ticket.
	held := map[string]bool{}
	work := siteWork{}
	if s.board != nil {
		work = s.board.sites[p]
	}
	unapproved := 0
	for _, r := range work.rows {
		what := r.Ticket + "  " + r.Title
		switch st := r.state(); st {
		case workReview, workFailed:
			rank, kind := 5, "review"
			if st == workFailed {
				rank, kind = 3, "failed"
			}
			if ended := r.run.FinishedAt; ended != nil {
				held[r.run.ID] = true
				s.ticket(put(rank, kind, p, what, age(s.at.Sub(*ended)), r.reason()), p, eng, r)
			}
		case workUnrouted:
			if slices.Contains(r.t.Labels, eng.Project.Tickets.ApproveLabel) {
				s.ticket(put(6, "unrouted", p, what, "", "Approved, but no rule matches. Add a route or change its type or labels, then approve it again"), p, eng, r)
			}
		case workTriaging:
			if r.Decision.Stuck {
				s.ticket(put(6, "council", p, what, "", r.reason()), p, eng, r)
			}
		case workUnapproved:
			unapproved++
		}
	}
	if unapproved > 0 {
		put(7, "approval", p, countTickets(unapproved)+" to approve", "", "Read and approve them on the Work screen").tab = tabWork
	}
	if work.err != nil {
		put(0, "broken", p, "could not read tickets", "", eng.Store.Secrets.Redact(work.err.Error()))
	}

	failures, err := db.Failures(ctx, s.at.Add(-failureAge), failureLimit, s.councilRun(p, eng))
	if err != nil {
		return err
	}
	for _, r := range failures {
		if held[r.ID] {
			continue
		}
		e := put(3, "failed", p, fmt.Sprintf("%s  %s", r.Flow, r.EventID), age(s.at.Sub(r.StartedAt)), r.ID+" "+r.Status+": "+r.Error)
		e.run = r.ID
		e.key += "\x00" + r.ID // runs of one event would share a row otherwise
		e.actions = []action{dismiss(db, store.DismissRun, r.ID)}
	}

	winners, err := db.Winners(ctx, failureLimit)
	if err != nil {
		return err
	}
	best, why := map[string]store.Candidate{}, map[string]string{}
	var names []string
	for _, c := range winners {
		x, err := db.Experiment(ctx, c.Experiment)
		if err != nil {
			return err
		}
		if !engine.Improves(x, *c.Score) {
			continue
		}
		b, ok := best[c.Experiment]
		if !ok {
			names = append(names, c.Experiment)
		}
		if !ok || x.Minimize && *c.Score < *b.Score || !x.Minimize && *c.Score > *b.Score {
			best[c.Experiment], why[c.Experiment] = c, "First result; there is no measured baseline to compare with"
			if x.Score != nil {
				why[c.Experiment] = fmt.Sprintf("Beats the accepted score %g", *x.Score)
			}
		}
	}
	for _, name := range names {
		c := best[name]
		e := put(4, "winner", p, fmt.Sprintf("%s  score %g  %s", name, *c.Score, c.Agent), "", why[name]+" · "+c.Attempt)
		e.run, e.candidate = c.RunID, &c
		e.key += "\x00" + c.Attempt
		e.actions = []action{promote(eng, &c), dismiss(db, store.DismissAttempt, c.Attempt)}
	}
	return nil
}

// councilRun tells which failed runs are the council's and need no look of
// their own. A ticket it gave no verdict on is judged again by itself, or has a
// row once Mola stops trying; one that is closed needs no verdict. That leaves
// a run that failed on a ticket with a verdict, such as one judged again.
func (s *snapshot) councilRun(p *site, eng *engine.Engine) func(store.Run) bool {
	c := eng.Project.Tickets.Council
	if c == nil || s.board == nil {
		return nil
	}
	work, read := s.board.sites[p]
	if !read || work.err != nil {
		return nil // nothing else would show them
	}
	judged := map[string]bool{}
	for _, r := range work.rows {
		judged[r.Ticket] = r.t.Council.Fields != nil
	}
	return func(r store.Run) bool {
		var ev struct{ Issue string }
		// A saved event can be a redaction marker.
		if r.Flow != c.Flow || json.Unmarshal([]byte(r.Event), &ev) != nil || ev.Issue == "" {
			return false
		}
		return !judged[ev.Issue]
	}
}

// closeTicket closes a ticket nobody should work on, with an optional reason.
func closeTicket(eng *engine.Engine, project string, t ticket.Ticket, r routeRow, withSource func(context.Context, func(ticket.Source) error) error, settle func(context.Context, string, error) (string, error)) action {
	return action{key: "x", verb: "close", tickets: true, judges: true, input: "reason, optional",
		ask:  "Close " + t.ID + " without doing it?" + filedStayOpen(len(r.filed)),
		does: "close in " + project + " without doing it." + filedStayOpen(len(r.filed)),
		check: func(reason string) (string, error) {
			if f := eng.Store.Secrets.First(reason); f != nil {
				return "", fmt.Errorf("this looks like it contains a secret (%s); notes are kept, so leave it out", f.Kind)
			}
			return "", nil
		},
		respond: func(ctx context.Context, reason string) (string, error) {
			reason = strings.TrimSpace(reason)
			note := "Closed from the Mola dashboard without doing it"
			if reason != "" {
				note += ": " + reason
			}
			err := withSource(ctx, func(src ticket.Source) error { return ticket.Close(ctx, src, t, note) })
			if r.run != nil {
				return settle(ctx, "Closed "+t.ID, err)
			}
			return "Closed " + t.ID, err
		}}
}

func countTickets(n int) string { return plural(n, "ticket") }

func dismiss(db *store.Store, kind, id string) action {
	return action{key: "x", verb: "dismiss", ask: "Hide " + id + " from this list? Its history is kept.", does: "hide from this list", run: func(ctx context.Context) (string, error) {
		return "Dismissed " + id, db.Dismiss(ctx, kind, id)
	}}
}

func promote(e *engine.Engine, c *store.Candidate) action {
	return action{key: "p", verb: "promote", ask: "Verify and promote " + c.Attempt + "?", does: "verify, then promote for " + c.Experiment, run: func(ctx context.Context) (string, error) {
		result, err := e.Promote(ctx, c.RunID, c.Seq)
		return "Accepted " + result.Attempt, err
	}}
}

// work lists every project's tickets with their destination and state.
func (s *snapshot) work() {
	for _, p := range s.sites {
		eng, err := p.engine()
		w, read := siteWork{}, false
		if s.board != nil {
			w, read = s.board.sites[p]
		}
		head, detail := countTickets(len(w.rows)), p.dir
		switch {
		case err != nil:
			head, detail = "project does not load", err.Error()
		case !read:
			head = "reading tickets…"
		case w.noRoutes:
			head = "no routes in mola.yaml"
		case w.err != nil:
			head, detail = "could not read tickets", eng.Store.Secrets.Redact(w.err.Error())
		}
		s.rows = append(s.rows, entry{eng: eng, key: p.dir, label: p.name + "   ·   " + head, detail: detail})
		heading := len(s.rows) - 1
		for _, r := range w.rows {
			s.rows[heading].members = append(s.rows[heading].members, p.dir+r.Ticket)
			to := ""
			if f := r.flow(); f != "" {
				to = "→ " + f
			}
			s.rows = append(s.rows, entry{eng: eng, key: p.dir + r.Ticket,
				label:  fmt.Sprintf("  %-11s %-14s %-12s P%d  %s", r.state(), to, r.Ticket, r.Priority, r.Title),
				detail: eng.Store.Secrets.Redact(r.reason())})
			s.ticket(&s.rows[len(s.rows)-1], p, eng, r)
		}
	}
}

// ticket adds the ticket's text and the decisions its state allows.
func (s *snapshot) ticket(e *entry, p *site, eng *engine.Engine, r routeRow) {
	label, t := eng.Project.Tickets.ApproveLabel, r.t
	scan := eng.Store.Secrets
	e.title, e.ticket, e.rev = r.Ticket, p.dir+"\x00"+r.Ticket, r.eid
	orNone := func(s string) string {
		if strings.TrimSpace(s) == "" {
			return "(none)"
		}
		return scan.Redact(s)
	}
	e.text = []string{r.Title, "", fmt.Sprintf("%s · priority %d · %s", r.Type, r.Priority, t.Status),
		"labels: " + strings.Join(r.Labels, ", "), r.state() + ": " + scan.Redact(r.reason()), "", "Description"}
	for _, part := range []string{orNone(t.Description), "", "Done when", orNone(t.Acceptance)} {
		e.text = append(e.text, strings.Split(part, "\n")...)
	}
	state := r.state()
	e.state = state + " " + r.flow()
	if r.run != nil {
		e.run = r.run.ID
	}
	// Each decision opens the project's tickets only while it runs.
	withSource := func(ctx context.Context, do func(ticket.Source) error) error {
		src, err := ticketdb.SourceFor(eng.Project)
		if err != nil {
			return err
		}
		defer src.Close()
		return do(src)
	}
	settle := func(ctx context.Context, msg string, err error) (string, error) {
		// The operator has dealt with this run, whatever its outcome.
		if err == nil {
			err = eng.Store.Dismiss(ctx, store.DismissRun, r.run.ID)
		}
		return msg, err
	}
	if state == workReview || state == workFailed {
		e.actions = append(e.actions, action{key: "c", verb: "complete", tickets: true, judges: true, ask: "Accept the work and close " + t.ID + "?" + filedStayOpen(len(r.filed)),
			does: "accept run " + r.run.ID + " and close in " + p.name + "." + filedStayOpen(len(r.filed)), run: func(ctx context.Context) (string, error) {
				return settle(ctx, "Closed "+t.ID, withSource(ctx, func(src ticket.Source) error {
					return ticket.Complete(ctx, src, t, r.run.ID)
				}))
			}})
		if strings.HasPrefix(t.Assignee, ticket.ClaimPrefix) {
			then := " If still approved, it will run again."
			if t.Status == ticketdb.StatusDeferred {
				// Release clears the assignee and keeps the status.
				then = " It stays deferred until you reopen it."
			}
			e.actions = append(e.actions, action{key: "r", verb: "release", tickets: true, ask: "Release " + t.ID + "?" + then + filedStayOpen(len(r.filed)),
				does: "release in " + p.name + "." + then + filedStayOpen(len(r.filed)), run: func(ctx context.Context) (string, error) {
					return settle(ctx, "Released "+t.ID, withSource(ctx, func(src ticket.Source) error {
						return ticket.Release(ctx, src, t)
					}))
				}})
		}
	}
	if len(r.filed) > 0 && (state == workReview || state == workFailed) {
		e.actions = append(e.actions, closeFiled(eng.Project, p.name, r.run.ID, r.filed))
	}
	if state == workUnapproved {
		to := r.Decision.Flow + " in " + p.name
		ask, does := "Approve "+t.ID+" to run "+r.Decision.Flow, "approve to run "+to
		if was := scan.Redact(t.ApprovedFlow); was != "" && slices.Contains(t.Labels, label) {
			ask += " instead of " + was
			does = "approve again, to run " + to + ", instead of " + was
		}
		e.actions = append(e.actions, action{key: "a", verb: "approve", tickets: true, judges: true, ask: ask + "?",
			does: does, to: "run " + to, run: func(ctx context.Context) (string, error) {
				return "Approved " + t.ID, withSource(ctx, func(src ticket.Source) error {
					return ticket.Approve(ctx, src, eng.Project, server.Verdicts(eng.Store), t, r.Decision)
				})
			}})
	}
	if state != workRunning && slices.Contains(t.Labels, label) {
		e.actions = append(e.actions, action{key: "h", verb: "hold", tickets: true, ask: "Remove approval from " + t.ID + "? It won't start again until approved.",
			does: "remove approval in " + p.name, run: func(ctx context.Context) (string, error) {
				return "Holding " + t.ID, withSource(ctx, func(src ticket.Source) error {
					return ticket.Hold(ctx, src, label, t.ID)
				})
			}})
	}
	if state == workRouted || state == workQueued {
		n := pollNow(eng, p.name, r.flow())
		n.ready = readyFor(s.board.sites[p].rows, r.flow(), n.does)
		e.actions = append(e.actions, n)
	}
	if state != workRunning && state != workInProgress {
		e.actions = append(e.actions, closeTicket(eng, p.name, t, r, withSource, settle))
	}
}

// filedStayOpen warns that completing or releasing a run leaves what it filed
// open, and that f goes with the row: mola ticket close -filed-by is left.
func filedStayOpen(n int) string {
	switch n {
	case 0:
		return ""
	case 1:
		return " 1 filed ticket stays open, closable from the CLI."
	}
	return fmt.Sprintf(" %d filed tickets stay open, closable from the CLI.", n)
}

// closeFiled closes the tickets a run filed, exactly as the operator was
// shown them: one filed, claimed or edited since stays open. A run may file
// any number, so they are listed as text, not in the question. Leaving one
// open is an error, or a decision about several runs would count it as done.
func closeFiled(p *config.Project, project, run string, filed []ticketdb.Ticket) action {
	list := []string{fmt.Sprintf("Run %s filed %s that no one has claimed:", run, countTickets(len(filed))), ""}
	for _, t := range filed {
		list = append(list, t.ID+"  "+t.Title)
	}
	const kept = "Any claimed or edited since stay open."
	ask := fmt.Sprintf("Close the %s listed above? %s", countTickets(len(filed)), kept)
	return action{key: "f", verb: "close filed", ask: ask, also: kept, does: "close what its run filed in " + project, list: list, tickets: true, run: func(ctx context.Context) (string, error) {
		s, err := ticketdb.OpenExisting(ticketdb.Path(p), ticketdb.OptionsFor(p))
		if err != nil {
			return "", err
		}
		defer s.Close()
		closed, skipped, err := s.CloseFiled(ctx, ticketdb.Operator, filed, "Operator closed what Mola run "+run+" filed")
		if err != nil || len(skipped) == 0 {
			return fmt.Sprintf("Closed %s run %s filed", countTickets(len(closed)), run), err
		}
		msg := fmt.Sprintf("closed %d of the %s run %s filed", len(closed), countTickets(len(filed)), run)
		for _, sk := range skipped {
			msg += fmt.Sprintf("; kept %s: %v", sk.ID, sk.Err)
		}
		return "", errors.New(msg)
	}}
}
