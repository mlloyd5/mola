package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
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
	failed    bool   // accepts the work of a run that failed, which a question about several rows counts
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
	// prepare reads what the question has to show, and asks about all the
	// items it gets at once. Items of another kind can't join them.
	prepare func(context.Context, []item) (*prompt, error)
	kind    string
	starts  []pick // the tickets that n starts
	// now does something that needs no question.
	now   func() tea.Cmd
	alone bool   // for one row at a time
	about string // the verb with more words, for help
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

// The kinds of row on Attention, most urgent first.
const (
	rankBroken = iota
	rankInterrupted
	rankStale
	rankFailed
	rankWinner
	rankReview
	rankUnrouted
	rankApproval
	ranks
)

// waiting builds Attention's rows. at is when they were read.
type waiting struct {
	at    time.Time
	names int // columns for a project's name
	ranks [ranks][]entry
}

// put adds a row for what needs the operator in p since a time, if known.
func (w *waiting) put(rank int, kind string, p *site, what string, since time.Time, detail string) *entry {
	eng, _ := p.engine()
	if eng != nil {
		detail = eng.Store.Secrets.Redact(detail)
	}
	waited := ""
	if !since.IsZero() {
		waited = age(w.at.Sub(since))
	}
	name := ansi.Truncate(displayName(p.name), w.names, "…")
	w.ranks[rank] = append(w.ranks[rank], entry{eng: eng, key: kind + p.dir + what, word: kind,
		label: fmt.Sprintf("%-11s %-*s %-4s %s", kind, w.names, name, waited, what), detail: detail})
	return &w.ranks[rank][len(w.ranks[rank])-1]
}

// attention lists what needs an operator, most urgent kind first.
func (s *snapshot) attention(ctx context.Context) {
	w := &waiting{at: s.at}
	for _, p := range s.sites {
		w.names = min(14, max(w.names, ansi.StringWidth(displayName(p.name))))
	}
	for _, p := range s.sites {
		eng, err := p.engine()
		if err != nil {
			w.put(rankBroken, "broken", p, "project does not load", time.Time{}, err.Error())
			continue
		}
		if eng == nil {
			continue // still opening
		}
		if err := s.attentionFor(ctx, p, eng, w); err != nil {
			w.put(rankBroken, "broken", p, "could not read local state", time.Time{}, eng.Store.Secrets.Redact(err.Error()))
		}
	}
	for _, rows := range w.ranks {
		s.rows = append(s.rows, rows...)
	}
}

func (s *snapshot) attentionFor(ctx context.Context, p *site, eng *engine.Engine, w *waiting) error {
	db := eng.Store
	polls, err := db.PollErrors(ctx)
	if err != nil {
		return err
	}
	for _, flow := range slices.Sorted(maps.Keys(polls)) {
		w.put(rankBroken, "broken", p, flow+"  can't run", polls[flow].At, cantRun(flow, polls[flow]))
	}
	// A run whose ticket has a row, and what it left in the inbox, are shown as
	// the ticket.
	shown := s.ticketsWaiting(p, eng, w)
	items, err := db.Inbox(ctx)
	if err != nil {
		return err
	}
	for _, i := range items {
		if i.RunID != "" && shown[i.RunID] {
			continue
		}
		// The ticket's later run says how it stands, and has a row if needed.
		if old, err := db.Superseded(ctx, i.RunID); err != nil {
			return err
		} else if !old {
			deliveryWaiting(ctx, p, db, i, w)
		}
	}
	names := map[string]string{} // what each run works on
	if s.board != nil {
		for _, r := range s.board.sites[p].rows {
			if r.run != nil {
				names[r.run.ID] = r.Ticket + "  " + r.Title
			}
		}
	}
	if err := runsLost(ctx, p, db, shown, names, w); err != nil {
		return err
	}

	failures, err := db.Failures(ctx, s.at.Add(-failureAge), failureLimit, s.councilRun(p, eng))
	if err != nil {
		return err
	}
	for _, r := range failures {
		if shown[r.ID] {
			continue
		}
		seen, err := p.signsOf(ctx, db, &r)
		if err != nil {
			return err
		}
		e := w.put(rankFailed, "failed", p, r.Flow+"  "+with(ending(&r, seen), r.EventID), *r.FinishedAt, whyEnded(&r))
		e.run, e.more = r.ID, runEvidence(eng, r.ID)
		e.key += "\x00" + r.ID // runs of one event would share a row otherwise
		e.actions = []action{dismiss(db, store.DismissRun, r.ID)}
	}
	return winnersWaiting(ctx, p, eng, w)
}

// with puts what is notable about a run before the name of its work.
func with(words []string, what string) string {
	if len(words) == 0 {
		return what
	}
	return strings.Join(words, ", ") + " · " + what
}

// ending says in a few words why a run stopped, if there is more to say than
// that it failed.
func ending(r *store.Run, seen signs) []string {
	words := slices.Clone(seen.words)
	switch {
	case r.Status == store.StatusLimit && !slices.Contains(words, "hit a limit"):
		words = slices.Insert(words, 0, "hit a limit")
	case r.Error == "stopped by operator":
		words = slices.Insert(words, 0, "stopped by you")
	}
	return words
}

// whyEnded is why a run ended badly, in one line. It is never blank.
func whyEnded(r *store.Run) string {
	why := cmp.Or(strings.Join(strings.Fields(r.Error), " "), "it gave no reason; see its timeline")
	return "run " + r.ID + " " + r.Status + ": " + why
}

// ticketsWaiting adds the tickets that need the operator and returns the runs
// behind them.
func (s *snapshot) ticketsWaiting(p *site, eng *engine.Engine, w *waiting) map[string]bool {
	shown := map[string]bool{}
	work := siteWork{}
	if s.board != nil {
		work = s.board.sites[p]
	}
	unapproved, since := 0, time.Time{}
	for _, r := range work.rows {
		what := r.Ticket + "  " + r.Title
		switch st := r.state(); st {
		case workCut:
			shown[r.run.ID] = true
			lost := r.run.StartedAt
			if a := work.active[r.run.ID]; !a.Heartbeat.IsZero() {
				lost = a.Heartbeat
			}
			s.ticket(w.put(rankInterrupted, workCut, p, what, lost, r.reason()), p, eng, r)
		case workReview, workFailed:
			if r.run.FinishedAt == nil {
				continue
			}
			shown[r.run.ID] = true
			rank := rankReview
			if st == workFailed {
				rank = rankFailed
			}
			s.ticket(w.put(rank, st, p, r.Ticket+"  "+with(r.ended, r.Title), *r.run.FinishedAt, r.reason()), p, eng, r)
		case workUnrouted:
			if slices.Contains(r.t.Labels, eng.Project.Tickets.ApproveLabel) {
				s.ticket(w.put(rankUnrouted, workUnrouted, p, what, r.t.Updated, "Approved, but no rule matches. Add a route or change its type or labels, then approve it again"), p, eng, r)
			}
		case workTriaging:
			if r.Decision.Stuck {
				s.ticket(w.put(rankUnrouted, "council", p, what, r.t.Updated, r.reason()), p, eng, r)
			}
		case workUnapproved:
			unapproved++
			if since.IsZero() || r.t.Updated.Before(since) {
				since = r.t.Updated
			}
		}
	}
	if unapproved > 0 {
		e := w.put(rankApproval, "approval", p, countTickets(unapproved)+" to approve", since, "Enter opens Work, where n approves and starts a ticket and a only approves it")
		e.tab = tabWork
	}
	if work.err != nil {
		w.put(rankBroken, "broken", p, "could not read tickets", time.Time{}, eng.Store.Secrets.Redact(work.err.Error()))
	}
	return shown
}

// deliveryWaiting adds a delivery that Mola won't run again by itself.
func deliveryWaiting(ctx context.Context, p *site, db *store.Store, i store.Delivery, w *waiting) {
	what := fmt.Sprintf("%s #%d  %s", i.Flow, i.ID, i.EventID)
	ack := action{key: "a", verb: "ack", about: "leave it as it is, and run nothing", ask: fmt.Sprintf("Dismiss delivery #%d without running it again?", i.ID),
		does: "dismiss " + i.Flow + " in " + p.name + " without running it again", run: func(ctx context.Context) (string, error) {
			return fmt.Sprintf("Acknowledged #%d", i.ID), db.Resolve(ctx, i.ID, "ack")
		}}
	switch i.State {
	case "review":
		since, eng := time.Time{}, (*engine.Engine)(nil)
		detail := "Workers took it " + plural(i.Attempts, "time") + " and never started a run"
		if run, err := db.LookupRun(ctx, i.RunID); i.RunID != "" && err == nil {
			detail = "Stop the worker and check its effects before choosing · " + i.RunID
			if since = run.StartedAt; run.FinishedAt != nil {
				since, detail = *run.FinishedAt, detail+" "+run.Status+": "+cmp.Or(run.Error, "no reason given")
			}
			eng, _ = p.engine()
		}
		e := w.put(rankInterrupted, workCut, p, what, since, detail)
		e.run, e.title = i.RunID, fmt.Sprintf("#%d", i.ID)
		if eng != nil {
			e.more = runEvidence(eng, i.RunID)
		}
		ack.ask, ack.stopped = fmt.Sprintf("Close #%d without running it again?", i.ID), true
		e.actions = []action{retry(db, p.name, i.Flow, i.ID), ack}
	case "quarantined":
		e := w.put(rankInterrupted, "quarantined", p, what, time.Time{}, "The payload could not be used safely; send a corrected event with a new ID")
		e.title, e.actions = fmt.Sprintf("#%d", i.ID), []action{ack}
	}
}

// retry queues a delivery again, once its worker is known to have stopped.
func retry(db *store.Store, project, flow string, id int64) action {
	return action{key: "r", verb: "retry", about: "run it again from the start", stopped: true, tickets: true, ask: fmt.Sprintf("Run #%d again from the start?", id),
		does: "run " + flow + " in " + project + " again from the start", run: func(ctx context.Context) (string, error) {
			return fmt.Sprintf("Queued #%d for the next poll", id), db.Resolve(ctx, id, "retry")
		}}
}

// runsLost adds the runs whose worker went silent, unless their ticket has a
// row.
func runsLost(ctx context.Context, p *site, db *store.Store, shown map[string]bool, names map[string]string, w *waiting) error {
	active, err := db.Active(ctx)
	if err != nil {
		return err
	}
	for _, a := range active {
		if a.State != "stale" || shown[a.RunID] {
			continue
		}
		delivery, end, err := giveUp(ctx, db, &store.Run{ID: a.RunID})
		if err != nil {
			return err
		}
		e := w.put(rankStale, "stale", p, a.Flow+"  "+cmp.Or(names[a.RunID], a.RunID), a.Heartbeat, "No heartbeat: crashed, asleep or very busy")
		e.key += "\x00" + a.RunID
		e.run = a.RunID
		if end == "" {
			e.cannot = []noKey{{"m", "mark failed", "its lease lasts for a minute after its last heartbeat; wait for that"}}
			continue
		}
		if delivery != 0 {
			e.detail += ". Its lease has passed, so it can be given up or run again"
			e.actions = []action{retry(db, p.name, a.Flow, delivery), endLost(db, p.name, a.Flow, a.RunID, delivery)}
			continue
		}
		e.actions = []action{endLost(db, p.name, a.Flow, a.RunID, 0)}
	}
	return nil
}

// endLost marks a run failed whose worker is gone.
func endLost(db *store.Store, project, flow, id string, delivery int64) action {
	ask := "Mark manual run " + id + " failed?"
	if delivery != 0 {
		ask = "Mark run " + id + " failed, without running it again?"
	}
	return action{key: "m", verb: "mark failed", about: "end it, since its worker is gone", stopped: true, tickets: true, ask: ask,
		does: "mark this run of " + flow + " in " + project + " failed", run: func(ctx context.Context) (string, error) {
			return "Marked " + id + " failed", endRun(ctx, db, id, delivery)
		}}
}

// endRun ends a run whose worker is gone, through its delivery if it has one.
func endRun(ctx context.Context, db *store.Store, id string, delivery int64) error {
	if delivery != 0 {
		return db.Resolve(ctx, delivery, "ack")
	}
	return db.ReconcileManual(ctx, id)
}

// winnersWaiting adds the best candidate of each experiment, if it improves on
// the baseline.
func winnersWaiting(ctx context.Context, p *site, eng *engine.Engine, w *waiting) error {
	db := eng.Store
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
		c, since := best[name], time.Time{}
		if run, err := db.LookupRun(ctx, c.RunID); err == nil && run.FinishedAt != nil {
			since = *run.FinishedAt
		}
		e := w.put(rankWinner, "winner", p, fmt.Sprintf("%s  score %g  %s", name, *c.Score, c.Agent), since, why[name]+" · "+c.Attempt)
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
	return action{key: "x", verb: "close", about: "nobody should do it; asks for a reason", tickets: true, judges: true, input: "reason, optional",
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
	return action{key: "x", verb: "dismiss", about: "hide it here; its history is kept", ask: "Hide " + id + " from this list? Its history is kept.", does: "hide from this list", run: func(ctx context.Context) (string, error) {
		return "Dismissed " + id, db.Dismiss(ctx, kind, id)
	}}
}

func promote(e *engine.Engine, c *store.Candidate) action {
	return action{key: "p", verb: "promote", about: "verify it, and make it what the next round starts from", ask: "Verify and promote " + c.Attempt + "?", does: "verify, then promote for " + c.Experiment, run: func(ctx context.Context) (string, error) {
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
			detail = "Add one, such as routes: [{match: {type: task}, flow: NAME}], to " + filepath.Join(p.dir, "mola.yaml") + " and start mola ui again"
		case w.err != nil:
			head, detail = "could not read tickets", eng.Store.Secrets.Redact(w.err.Error())
		case len(w.rows) == 0:
			detail = `mola ticket new "TITLE" files one, and a plan makes several (3 Plans) · ` + p.dir
			if names := w.unapplied(false); len(names) > 0 {
				detail = "3 Plans makes tickets of " + some(names) + `, and mola ticket new "TITLE" files one · ` + p.dir
			}
		}
		s.rows = append(s.rows, entry{eng: eng, key: p.dir, names: p.name, label: p.name + "   ·   " + head, detail: detail, members: []string{}})
		heading := len(s.rows) - 1
		for _, r := range w.rows {
			s.rows[heading].members = append(s.rows[heading].members, p.dir+r.Ticket)
			s.rows = append(s.rows, entry{eng: eng, key: p.dir + r.Ticket, level: 1, word: r.word(),
				label:  fmt.Sprintf("  %-11s %-14s %-12s P%d  %s", r.word(), r.to(), r.Ticket, r.Priority, r.Title),
				narrow: fmt.Sprintf("  %-11s %s  %s  %s", r.word(), r.Ticket, r.Title, r.to()),
				tail:   w.spent(r, s.at), detail: eng.Store.Secrets.Redact(r.reason())})
			s.ticket(&s.rows[len(s.rows)-1], p, eng, r)
		}
	}
}

// unapplied are the plans that have no tickets yet: those that could get them
// now, or those whose file has errors.
func (w siteWork) unapplied(invalid bool) []string {
	var out []string
	for _, pd := range w.plans {
		if pd.err == nil && pd.invalid == invalid && pd.tickets.Epic == nil {
			out = append(out, pd.name)
		}
	}
	return out
}

// ticketKey names a ticket the same on every screen.
func ticketKey(p *site, id string) string { return p.dir + "\x00" + id }

// ticket adds the ticket's text and the decisions its state allows.
func (s *snapshot) ticket(e *entry, p *site, eng *engine.Engine, r routeRow) {
	label, t := eng.Project.Tickets.ApproveLabel, r.t
	scan := eng.Store.Secrets
	e.title, e.ticket, e.rev = r.Ticket, ticketKey(p, r.Ticket), r.eid
	orNone := func(s string) string {
		if strings.TrimSpace(s) == "" {
			return "(none)"
		}
		return scan.Redact(s)
	}
	e.text = []string{r.Title, "", fmt.Sprintf("%s · %s · priority %d · %s", r.Ticket, r.Type, r.Priority, t.Status),
		"labels: " + strings.Join(r.Labels, ", "), r.word() + ": " + scan.Redact(r.reason()), "", "Description"}
	for _, part := range []string{orNone(t.Description), "", "Done when", orNone(t.Acceptance)} {
		e.text = append(e.text, strings.Split(part, "\n")...)
	}
	state := r.state()
	e.state = state + " " + r.flow()
	if r.run != nil {
		// What its run did stands before the ticket's own text.
		e.run, e.more, e.head = r.run.ID, runEvidence(eng, r.run.ID), 5
		if r.run.FinishedAt == nil {
			e.fresh = s.at.Format(time.TimeOnly)
		}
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
			err = eng.Store.Settle(ctx, t.ID, r.run.ID)
		}
		return msg, err
	}
	if state == workReview || state == workFailed {
		if a, why := advanceTicket(eng, p.name, r, settle); why == "" {
			e.actions = append(e.actions, a)
		} else {
			e.cannot = append(e.cannot, noKey{"a", "accept and move on", why})
		}
		e.actions = append(e.actions, action{key: "c", verb: "complete", about: "accept the work and close it", tickets: true, judges: true, failed: state == workFailed,
			ask:  r.accept("close "+t.ID) + "?" + filedStayOpen(len(r.filed)),
			does: r.accepting() + " and close in " + p.name + "." + filedStayOpen(len(r.filed)), run: func(ctx context.Context) (string, error) {
				return settle(ctx, "Closed "+t.ID, withSource(ctx, func(src ticket.Source) error {
					return ticket.Complete(ctx, src, t, r.run.ID)
				}))
			}})
		if strings.HasPrefix(t.Assignee, ticket.ClaimPrefix) {
			then, next := released(eng.Project, r)
			e.actions = append(e.actions, action{key: "r", verb: "release", about: "give it back, to run again", tickets: true, ask: "Release " + t.ID + "? " + then + filedStayOpen(len(r.filed)),
				does: "release in " + p.name + ". " + then + filedStayOpen(len(r.filed)), run: func(ctx context.Context) (string, error) {
					return settle(ctx, "Released "+t.ID+". "+next, withSource(ctx, func(src ticket.Source) error {
						return ticket.Release(ctx, src, t)
					}))
				}})
		} else if r.lost != 0 {
			e.actions = append(e.actions, retry(eng.Store, p.name, r.flow(), r.lost))
		}
	}
	if state == workCut {
		e.actions = append(e.actions, cutShort(eng, p.name, r, withSource)...)
	}
	if state == workRunning {
		e.offerStop(eng.Store, p.name, s.board.sites[p].active[r.run.ID])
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
		e.actions = append(e.actions, action{key: "a", verb: "approve", about: "let its flow start it", tickets: true, judges: true, ask: ask + "?",
			does: does, to: "run " + to, run: func(ctx context.Context) (string, error) {
				return "Approved " + t.ID, withSource(ctx, func(src ticket.Source) error {
					return ticket.Approve(ctx, src, eng.Project, server.Verdicts(eng.Store), t, r.Decision)
				})
			}})
	}
	if r.startable() {
		e.actions = append(e.actions, startTicket(eng, p, r))
	} else {
		e.cannot = append(e.cannot, noKey{"n", "start", e.held(operator{p: eng.Project}, r)})
	}
	if state != workRunning && state != workCut && slices.Contains(t.Labels, label) {
		e.actions = append(e.actions, action{key: "h", verb: "hold", about: "take its approval away", tickets: true, ask: "Remove approval from " + t.ID + "? It won't start again until approved.",
			does: "remove approval in " + p.name, run: func(ctx context.Context) (string, error) {
				return "Holding " + t.ID, withSource(ctx, func(src ticket.Source) error {
					return ticket.Hold(ctx, src, label, t.ID)
				})
			}})
	}
	switch state {
	case workRunning, workCut:
		e.cannot = append(e.cannot, noKey{"x", "close", "its run has to end first"})
	case workInProgress:
		e.cannot = append(e.cannot, noKey{"x", "close", "someone else has it"})
	default:
		e.actions = append(e.actions, closeTicket(eng, p.name, t, r, withSource, settle))
	}
}

// held says why r can't start, naming the keys of its row where they do what
// operator.held gives commands for.
func (e *entry) held(o operator, r routeRow) string {
	why := ""
	switch r.state() {
	case workCut:
		why = "its run was interrupted; once its worker has stopped, "
	case workReview:
		why = "its run finished" + r.inBrackets() + "; "
	case workFailed:
		why = "its run failed; "
		if r.refused != "" {
			why += r.refused + "; "
		}
	case workRunning:
		return "run " + r.run.ID + " is working on it; t follows it"
	default:
		return o.held(r, r.blocked)
	}
	var ways []string
	for _, a := range e.actions {
		what := map[string]string{"a": "accepts its work and moves it on", "c": "accepts it and closes the ticket", "r": "lets it start again", "m": "only marks the run failed"}[a.key]
		if what != "" && (a.key != "r" || r.refused == "") {
			ways = append(ways, a.key+" "+what)
		}
	}
	return why + strings.Join(ways, ", ")
}

// accept asks whether to accept the work of r's run and do then, and says so
// if the run failed or left something to look at.
func (r routeRow) accept(then string) string {
	switch {
	case r.state() == workFailed:
		return "Run " + r.run.ID + " ended " + r.run.Status + r.inBrackets() + ". Accept its work anyway, and " + then
	case len(r.ended) > 0:
		return capitalize(r.finished()) + ". Accept its work and " + then
	}
	return "Accept the work and " + then
}

// accepting is the same for a line of a list, which hides the rows that say
// how the runs ended.
func (r routeRow) accepting() string {
	switch {
	case r.state() != workFailed:
		return "accept run " + r.run.ID + r.inBrackets()
	case len(r.ended) == 0 && r.run.Status != store.StatusFailed:
		return "accept FAILED run " + r.run.ID + " (" + r.run.Status + ")"
	}
	return "accept FAILED run " + r.run.ID + r.inBrackets()
}

// released says what happens to r's ticket once its run no longer holds it,
// and what the operator can do then.
func released(p *config.Project, r routeRow) (then, next string) {
	flow := r.Decision.Flow
	switch {
	case r.refused != "":
		return capitalize(r.refused) + ".", capitalize(r.refused)
	case r.t.Status == ticketdb.StatusDeferred:
		// Release clears the assignee and keeps the status.
		return "It stays deferred until you reopen it.", "It is deferred: mola ticket reopen " + r.Ticket + " lets it run"
	case r.Decision.State == ticket.Unrouted:
		return "No route takes it now, so it won't run again.", "No route takes it: add one to mola.yaml, or change its type or labels"
	case flow == "":
		return "The council judges it before it can run again.", "The council judges it next; then n on Work starts it"
	case slices.Contains(r.t.Labels, p.Tickets.ApproveLabel) && r.t.ApprovedFlow == flow:
		return "It is still approved for " + flow + ", so mola serve, the next poll or n runs it again.", "n on Work starts it again, and so does mola serve"
	}
	return "It needs your approval before it runs again.", "n on Work approves it for " + flow + " and starts it"
}

// advanceTicket accepts a run's work and moves its ticket to the next stage,
// like mola advance, or says why it can't.
func advanceTicket(eng *engine.Engine, project string, r routeRow, settle func(context.Context, string, error) (string, error)) (action, string) {
	p, t := eng.Project, r.t
	from, to, did, err := nextStage(p, t, r.run)
	if err != nil {
		return action{}, err.Error()
	}
	if t.Status != ticketdb.StatusInProgress || t.Assignee != ticket.ClaimPrefix+r.run.ID {
		return action{}, "its run doesn't hold it: a flow has to claim its ticket for its work to be accepted"
	}
	path := cmp.Or(from, "no stage") + " to " + to
	if did != "" {
		path += " (run " + r.run.ID + " did " + did + ")"
	}
	// It names no flow: the council may have to judge the ticket first.
	return action{key: "a", verb: "advance", tickets: true, judges: true, failed: r.state() == workFailed, ask: r.accept("move "+t.ID+" from "+path) + "? It waits there for your approval." + filedStayOpen(len(r.filed)),
		about: "accept the work and move it from " + path, does: r.accepting() + " and move from " + path + " in " + project,
		run: func(ctx context.Context) (string, error) {
			o := operator{p: p}
			s, err := o.tickets()
			if err != nil {
				return "", err
			}
			defer s.Close()
			a, err := readAdvance(ctx, p, s, eng.Store, t.ID)
			if err != nil {
				return "", err
			}
			if a.ticket.Common().Revision != t.Revision || a.run.ID != r.run.ID || a.to != to {
				return "", fmt.Errorf("%s changed since you read it; look at it again, then advance it", t.ID)
			}
			return settle(ctx, "Moved "+t.ID+" to "+to+". "+a.whatNext(), a.do(ctx, s, eng.Store, false))
		}}, ""
}

// whatNext says what the ticket needs in its new stage.
func (a advance) whatNext() string {
	switch {
	case a.next.State == ticket.Triaging:
		return "The council judges it next; then n starts it"
	case a.next.Flow == "":
		return "No route takes it there: " + a.next.Why
	}
	return "Read it, then n approves it and starts the flow " + a.next.Flow
}

// cutShort is what to do with a ticket whose run lost its worker. All of it
// ends that run first.
func cutShort(eng *engine.Engine, project string, r routeRow, withSource func(context.Context, func(ticket.Source) error) error) []action {
	db, t, id := eng.Store, r.t, r.run.ID
	end := func(ctx context.Context) error { return endRun(ctx, db, id, r.lost) }
	failed := action{key: "m", verb: "mark failed", stopped: true, tickets: true, about: "end its run, to judge what it did",
		ask: "Mark run " + id + " failed? " + t.ID + " keeps it, so you can still accept or release its work.", does: "mark its run failed in " + project,
		run: func(ctx context.Context) (string, error) { return "Marked " + id + " failed", end(ctx) }}
	if t.Assignee == "" {
		if r.lost == 0 {
			return []action{failed}
		}
		return []action{retry(db, project, r.flow(), r.lost), failed}
	}
	then, next := released(eng.Project, r)
	return []action{{key: "r", verb: "release", stopped: true, tickets: true, about: "end its run and let the ticket start again",
		ask: "End run " + id + " and release " + t.ID + "? " + then, does: "end its run and release in " + project + ". " + then,
		run: func(ctx context.Context) (string, error) {
			// The ticket first: if it changed, its run stays to be looked at.
			err := withSource(ctx, func(src ticket.Source) error { return ticket.Release(ctx, src, t) })
			if err == nil {
				err = end(ctx)
			}
			return "Released " + t.ID + ". " + next, err
		}}, failed}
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
	return action{key: "f", verb: "close filed", about: "close the tickets its run filed", ask: ask, also: kept, does: "close what its run filed in " + project, list: list, tickets: true, run: func(ctx context.Context) (string, error) {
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
