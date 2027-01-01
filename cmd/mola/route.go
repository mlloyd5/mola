package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/secret"
	"github.com/mlloyd5/mola/internal/server"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// routeRow is one ticket in the dry run.
type routeRow struct {
	Project  string            `json:"project,omitempty"`
	Ticket   string            `json:"ticket"`
	Title    string            `json:"title"`
	Type     string            `json:"type"`
	Priority int               `json:"priority"`
	Labels   []string          `json:"labels,omitempty"`
	Council  map[string]string `json:"council,omitempty"` // the council's verdict, once judged
	Decision ticket.Decision   `json:"decision"`
	// Delivery is set once this revision has been queued for its flow (see
	// addDeliveries).
	Delivery *store.Delivery `json:"delivery,omitempty"`

	t        ticket.Ticket     // unredacted
	eid      string            // the ticket's event ID in the inbox
	run      *store.Run        // the run working on it, not in a dry run
	giveUp   string            // the command that ends run, if its worker is gone (see addLost)
	lost     int64             // the delivery that run left for the operator to resolve, or 0
	blocked  string            // what it waits for, if a plan's ticket
	filed    []ticketdb.Ticket // open tickets that run created, if it finished
	ended    []string          // what is notable about how it finished (see ending)
	accepted string            // what its accept step decided, "" without one
	after    *store.Acceptance // what became of the work that it accepted, or nil

	stuck   string // why mola serve can't run its flow now, or ""
	refused string // why its flow won't run it again (see addRefused), or ""

	stopping bool // the operator asked the run to stop
}

// cmdRoute is a dry run: it reads tickets and prints decisions, and never
// queues, claims or edits anything.
func cmdRoute(ctx context.Context, proj *config.Project, args []string, w io.Writer) error {
	fs := newFlags("route")
	all := fs.Bool("all", false, "every listed project")
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	const usage = "route [-json] [-all | TICKET]"
	if err := wantArgs(fs.Args(), 0, 1, usage); err != nil {
		return err
	}
	if *all && fs.NArg() > 0 {
		return fmt.Errorf("usage: mola %s", usage)
	}
	if fs.NArg() == 1 {
		return explainRoute(ctx, proj, fs.Arg(0), *asJSON, w)
	}
	if !*all {
		rows, err := routeRows(ctx, proj)
		if err != nil {
			return err
		}
		if *asJSON {
			return json.NewEncoder(w).Encode(rows)
		}
		return printRoutes(w, rows)
	}

	refs, err := config.Projects()
	if err != nil {
		return err
	}
	if len(refs) == 0 {
		return fmt.Errorf("no projects listed; add one with: mola projects add DIR")
	}
	// One broken project must not hide the others.
	var failed []error
	out := []routeRow{}
	for i, ref := range refs {
		p, err := config.Load(ref.Dir)
		var rows []routeRow
		if err == nil {
			rows, err = routeRows(ctx, p)
		}
		if err != nil {
			scan := secret.New(os.Environ(), nil)
			if p != nil {
				scan = p.Secrets()
			}
			failed = append(failed, fmt.Errorf("%s: %s", ref.Name, scan.Redact(err.Error())))
		}
		for j := range rows {
			rows[j].Project = ref.Name
		}
		out = append(out, rows...)
		if *asJSON {
			continue
		}
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "%s  %s\n", displayName(ref.Name), displayName(ref.Dir))
		if err != nil {
			fmt.Fprintln(w, "could not read this project")
		} else if err := printRoutes(w, rows); err != nil {
			return err
		}
	}
	if *asJSON {
		if err := json.NewEncoder(w).Encode(out); err != nil {
			return err
		}
	}
	return errors.Join(failed...)
}

func routeRows(ctx context.Context, p *config.Project) ([]routeRow, error) {
	st, err := openExisting(p)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return ticketRows(ctx, p, nil, "open")
	}
	defer st.Close()
	rows, err := ticketRows(ctx, p, server.Verdicts(st), "open")
	if err != nil {
		return nil, err
	}
	if err := addDeliveries(ctx, st, rows); err != nil {
		return nil, err
	}
	addRefused(ctx, p, st, rows)
	for i, r := range rows {
		rows[i] = r.asShown()
	}
	return rows, nil
}

// asShown returns r with the state and reason of the table as its decision, which
// is what the JSON output has.
func (r routeRow) asShown() routeRow {
	r.Decision.State, r.Decision.Why = r.shown(), r.why()
	return r
}

// addRefused notes the tickets that have used up an objective limit of their
// flow. Another run would end at once, however often the ticket is approved.
func addRefused(ctx context.Context, p *config.Project, st *store.Store, rows []routeRow) {
	for i, r := range rows {
		switch r.state() {
		case workRouted, workUnapproved, workQueued, workFailed:
		default:
			continue
		}
		fl := p.Flows[r.flow()]
		if fl == nil {
			continue
		}
		// Any other error is for the run to report.
		if err := engine.Refusal(ctx, st, fl, r.t.Event(r.eid, r.Decision).Data); errors.Is(err, store.ErrBudget) {
			// This names the file, so it leaves out the error's own advice.
			why, _, _ := strings.Cut(strings.TrimPrefix(err.Error(), store.ErrBudget.Error()+": "), "; ")
			rows[i].refused = fmt.Sprintf("flow %s won't run it again (%s); that takes a new limits.objective_group in %s, since changing the number isn't enough",
				fl.Name, why, flowFile(p, fl))
		}
	}
}

func flowFile(p *config.Project, fl *config.Flow) string {
	if rel, err := filepath.Rel(p.Dir, fl.Path); err == nil {
		return rel
	}
	return fl.Path
}

// ticketRows reads tickets and decides each one. With no verdicts, rules
// that need the council show their tickets as triaging.
func ticketRows(ctx context.Context, p *config.Project, verdicts ticket.Verdicts, statuses ...string) ([]routeRow, error) {
	src, err := ticketdb.SourceFor(p)
	if err != nil {
		return nil, err
	}
	defer src.Close()
	open, err := src.List(ctx, statuses...)
	if err != nil {
		return nil, err
	}
	if err := ticket.Judge(ctx, p, verdicts, open); err != nil {
		return nil, err
	}
	ready, err := src.Ready(ctx)
	if err != nil {
		return nil, err
	}
	isReady := map[string]bool{}
	for _, t := range ready {
		isReady[t.ID] = true
	}
	scan := p.Secrets()
	rows := []routeRow{}
	for _, t := range open {
		rows = append(rows, newRouteRow(scan, src, t, ticket.Decide(p, t, isReady[t.ID])))
	}
	return rows, nil
}

func newRouteRow(scan *secret.Scanner, src ticket.Source, t ticket.Ticket, d ticket.Decision) routeRow {
	labels := make([]string, len(t.Labels))
	for i, l := range t.Labels {
		labels[i] = scan.Redact(l)
	}
	d.Why = scan.Redact(d.Why)
	return routeRow{Ticket: t.ID, Title: scan.Redact(t.Title), Type: t.Type, Priority: t.Priority, Labels: labels,
		Council: t.Council.Fields, Decision: d, t: t, eid: src.EventID(t)}
}

// openExisting opens the project's database, or returns nil for a project
// that has never run, so a dry run doesn't create one.
func openExisting(p *config.Project) (*store.Store, error) {
	path := filepath.Join(p.Settings.StateDir, "mola.db")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return store.Open(path)
}

// addDeliveries notes tickets that were already queued. An unapproved one can
// only have run at this revision if its approval was given to a Mola that
// didn't record the flow. Approving it again would run finished work twice, so
// that run is noted; one still in the queue won't start and isn't.
func addDeliveries(ctx context.Context, st *store.Store, rows []routeRow) error {
	polls, err := st.PollErrors(ctx)
	if err != nil {
		return err
	}
	for i, r := range rows {
		if r.Decision.State != ticket.Routed && r.Decision.State != ticket.Unapproved {
			continue
		}
		d, err := st.Delivery(ctx, r.Decision.Flow, r.eid)
		if err != nil {
			return err
		}
		if d != nil && r.Decision.State == ticket.Unapproved && (d.RunID == "" || d.State == "queued" || d.State == "claimed") {
			continue
		}
		rows[i].Delivery = d
		if e, ok := polls[r.Decision.Flow]; ok && (d == nil || d.State == "queued") {
			rows[i].stuck = cantRun(r.Decision.Flow, e)
		}
	}
	return nil
}

// cantRun says why the running serve starts nothing for flow.
func cantRun(flow string, e store.PollError) string {
	return "mola serve can't run " + flow + ": " + oneLine(e.Error)
}

// shown is the state in the ROUTE column.
func (r routeRow) shown() string {
	switch {
	case r.state() == workSpent:
		return workSpent
	case r.Delivery != nil:
		return r.Delivery.State
	}
	return r.Decision.State
}

// destination is the ROUTE column: an arrow only for tickets that will move.
func (r routeRow) destination() string {
	switch state := r.shown(); {
	case state == ticket.Routed:
		return "→ " + r.Decision.Flow
	case r.Decision.Flow != "":
		return state + " (" + r.Decision.Flow + ")"
	default:
		return state
	}
}

func (r routeRow) why() string {
	if r.state() == workSpent {
		return r.refused
	}
	if r.stuck != "" && r.state() != workUnapproved {
		return r.stuck
	}
	if d := r.Delivery; d != nil {
		if d.RunID != "" {
			return "already handled by run " + d.RunID
		}
		return fmt.Sprintf("already in the inbox as #%d", d.ID)
	}
	return r.Decision.Why
}

func printRoutes(w io.Writer, rows []routeRow) error {
	if len(rows) == 0 {
		_, err := fmt.Fprintln(w, "no open tickets")
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "TICKET\tTYPE\tP\tROUTE\tWHY\tTITLE")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%s\n", r.Ticket, displayName(r.Type), r.Priority,
			r.destination(), displayName(r.why()), displayName(truncate(r.Title, 60)))
	}
	return tw.Flush()
}

type ruleCheck struct {
	Rule  int    `json:"rule"`
	Match string `json:"match"`
	Flow  string `json:"flow"`
	Miss  string `json:"miss,omitempty"` // why it doesn't match
}

// explainRoute shows how every rule judged one ticket.
func explainRoute(ctx context.Context, p *config.Project, id string, asJSON bool, w io.Writer) error {
	src, err := ticketdb.SourceFor(p)
	if err != nil {
		return err
	}
	defer src.Close()
	t, err := src.Show(ctx, id)
	if err != nil {
		return err
	}
	ready, err := src.Ready(ctx)
	if err != nil {
		return err
	}
	isReady := false
	for _, r := range ready {
		isReady = isReady || r.ID == t.ID
	}
	st, err := openExisting(p)
	if err != nil {
		return err
	}
	if st != nil {
		defer st.Close()
		ts := []ticket.Ticket{t}
		if err := ticket.Judge(ctx, p, server.Verdicts(st), ts); err != nil {
			return err
		}
		t = ts[0]
	}
	scan := p.Secrets()
	rows := []routeRow{newRouteRow(scan, src, t, ticket.Decide(p, t, isReady))}
	if st != nil {
		if err := addDeliveries(ctx, st, rows); err != nil {
			return err
		}
		addRefused(ctx, p, st, rows)
	}
	row := rows[0].asShown()
	checks := []ruleCheck{}
	for i, r := range p.Routes {
		checks = append(checks, ruleCheck{Rule: i + 1, Match: r.Match.String(), Flow: r.Flow,
			Miss: scan.Redact(r.Match.Check(t.Type, t.Labels, t.Priority, t.Council.Fields))})
	}
	if asJSON {
		return json.NewEncoder(w).Encode(struct {
			routeRow
			Rules []ruleCheck `json:"rules"`
		}{row, checks})
	}
	fmt.Fprintf(w, "%s  %s\n%s: %s\n", row.Ticket, displayName(row.Title), row.destination(), displayName(row.why()))
	if p.Tickets.Council != nil {
		fmt.Fprintf(w, "council: %s\n", displayName(verdictText(p.Tickets.Council, t.Council)))
	}
	fmt.Fprintln(w)
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "RULE\tMATCH\tFLOW\tRESULT")
	for _, c := range checks {
		result := "no: " + c.Miss
		if c.Miss == "" {
			result = "yes, but an earlier rule won"
			if c.Rule == row.Decision.Rule {
				result = "chosen"
			}
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\n", c.Rule, displayName(c.Match), c.Flow, displayName(result))
	}
	return tw.Flush()
}

func cmdProjects(args []string, w io.Writer) error {
	const usage = "projects [add [-name NAME] [DIR] | remove NAME]"
	if asksHelp(args) {
		_, err := plainArgs(args, 0, 0, usage)
		return err
	}
	if len(args) == 0 {
		refs, err := config.Projects()
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "PROJECT\tDIR")
		for _, r := range refs {
			fmt.Fprintf(tw, "%s\t%s\n", displayName(r.Name), displayName(r.Dir))
		}
		return tw.Flush()
	}
	switch args[0] {
	case "add":
		fs := newFlags("projects add")
		name := fs.String("name", "", "project name (default: directory name)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if err := wantArgs(fs.Args(), 0, 1, "projects add [-name NAME] [DIR]"); err != nil {
			return err
		}
		dir := fs.Arg(0)
		if dir == "" {
			dir = "."
		}
		ref, err := config.AddProject(*name, dir)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(w, "added %s  %s\n", displayName(ref.Name), displayName(ref.Dir))
		return err
	case "remove":
		pos := args[1:]
		if len(pos) != 1 || asksHelp(pos) { // else it is the name, also if it starts with a dash
			var err error
			if pos, err = plainArgs(pos, 1, 1, "projects remove NAME"); err != nil {
				return err
			}
		}
		return config.RemoveProject(pos[0])
	}
	return fmt.Errorf("usage: mola %s", usage)
}

// verdictText describes a verdict field by field, naming the fields the
// council split on.
func verdictText(c *config.Council, v ticket.Verdict) string {
	if v.Fields == nil {
		if v.Note != "" {
			return "no verdict yet: " + v.Note
		}
		return "no verdict yet"
	}
	var parts []string
	for _, f := range slices.Sorted(maps.Keys(c.Fields)) {
		val, ok := v.Fields[f]
		if !ok {
			val = "split"
		}
		parts = append(parts, f+" "+val)
	}
	return strings.Join(parts, ", ")
}

// councilVerdicts reads verdicts for a command that has no mola.db open. It
// opens the file only if a ticket has to be judged, and never creates it.
func councilVerdicts(p *config.Project) ticket.Verdicts {
	return func(ctx context.Context, key string) (ticket.Verdict, error) {
		st, err := openExisting(p)
		if st == nil {
			return ticket.Verdict{}, err
		}
		defer st.Close()
		return server.Verdicts(st)(ctx, key)
	}
}

// councilRuns reports whether a run belongs to p's council flow, for a command
// that has no mola.db open.
func councilRuns(p *config.Project) func(context.Context, string) (bool, error) {
	return func(ctx context.Context, run string) (bool, error) {
		if p.Tickets.Council == nil {
			return false, nil
		}
		st, err := openExisting(p)
		if st == nil {
			return false, err
		}
		defer st.Close()
		flow, err := st.RunFlow(ctx, run)
		return flow == p.Tickets.Council.Flow, err
	}
}

// triageFailed is the error of a sweep that judged some tickets and not others.
// Its last line sums up the sweep, because that is all the dashboard shows of a
// worker that stops at once.
func triageFailed(judged int, err error) error {
	errs := []error{err}
	if all, ok := err.(interface{ Unwrap() []error }); ok {
		errs = all.Unwrap()
	}
	left := ""
	if out := (*server.Outage)(nil); errors.As(err, &out) {
		left = fmt.Sprintf(", %d not tried", out.Left)
		errs = errs[:len(errs)-1] // it comes last
	}
	first := strings.ReplaceAll(errs[0].Error(), "\n", "; ")
	if len(errs) == 1 {
		return fmt.Errorf("judged %s; %s", countTickets(judged), first)
	}
	return fmt.Errorf("%w\njudged %s; no verdict on %d%s. First: %s", err, countTickets(judged), len(errs), left, first)
}

// cmdTriage runs the council now instead of waiting for mola serve.
func cmdTriage(ctx context.Context, srv *server.Server, args []string, w io.Writer) error {
	fs := newFlags("triage")
	force := fs.Bool("force", false, "judge the ticket again even if it has a verdict")
	if err := fs.Parse(args); err != nil {
		return err
	}
	p := srv.Engine.Project
	const usage = "triage [-force TICKET | TICKET]"
	if err := wantArgs(fs.Args(), 0, 1, usage); err != nil {
		return err
	}
	if *force && fs.NArg() == 0 {
		return fmt.Errorf("usage: mola %s", usage)
	}
	c := p.Tickets.Council
	if c == nil {
		return fmt.Errorf("no tickets.council in mola.yaml")
	}
	src, err := ticketdb.SourceFor(p)
	if err != nil {
		return err
	}
	defer src.Close()
	if fs.NArg() == 0 {
		n, err := srv.Triage(ctx, src, store.CouncilNow)
		if err != nil {
			return triageFailed(n, err)
		}
		_, err = fmt.Fprintf(w, "judged %s\n", countTickets(n))
		return err
	}
	t, err := src.Show(ctx, fs.Arg(0))
	if err != nil {
		return err
	}
	when := store.CouncilNow
	if *force {
		when = store.CouncilAgain
	}
	_, run, err := srv.Judge(ctx, src, t, when)
	if err != nil {
		return err
	}
	ts := []ticket.Ticket{t}
	if err := ticket.Judge(ctx, p, server.Verdicts(srv.Engine.Store), ts); err != nil {
		return err
	}
	text := displayName(verdictText(c, ts[0].Council))
	switch {
	case run != nil:
		_, err = fmt.Fprintf(w, "%s: %s (run %s, %s)\n", t.ID, text, run.ID, run.Status)
	case ts[0].Council.Fields != nil && !*force:
		_, err = fmt.Fprintf(w, "%s already judged: %s (use -force to judge again)\n", t.ID, text)
	default:
		err = fmt.Errorf("%s is being judged by another process; try again when it has finished", t.ID)
	}
	return err
}
