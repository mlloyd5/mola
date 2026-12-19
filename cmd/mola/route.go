package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"text/tabwriter"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/secret"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// routeRow is one ticket in the dry run.
type routeRow struct {
	Project  string          `json:"project,omitempty"`
	Ticket   string          `json:"ticket"`
	Title    string          `json:"title"`
	Type     string          `json:"type"`
	Priority int             `json:"priority"`
	Labels   []string        `json:"labels,omitempty"`
	Decision ticket.Decision `json:"decision"`
	// Delivery is set once this revision has been queued for its flow.
	Delivery *store.Delivery `json:"delivery,omitempty"`

	t     ticket.Ticket     // unredacted
	eid   string            // the ticket's event ID in the inbox
	run   *store.Run        // the run working on it, on the dashboard only
	filed []ticketdb.Ticket // open tickets that run created, if it finished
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
	if fs.NArg() > 1 || (*all && fs.NArg() > 0) {
		return fmt.Errorf("usage: mola route [-json] [-all | TICKET]")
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
	rows, err := ticketRows(ctx, p, "open")
	if err != nil {
		return nil, err
	}
	return rows, openDeliveries(ctx, p, rows)
}

func ticketRows(ctx context.Context, p *config.Project, statuses ...string) ([]routeRow, error) {
	src, err := ticketdb.SourceFor(p)
	if err != nil {
		return nil, err
	}
	defer src.Close()
	open, err := src.List(ctx, statuses...)
	if err != nil {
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
	return routeRow{Ticket: t.ID, Title: scan.Redact(t.Title), Type: t.Type, Priority: t.Priority, Labels: labels, Decision: d, t: t, eid: src.EventID(t)}
}

// openDeliveries leaves projects that have never run without a database.
func openDeliveries(ctx context.Context, p *config.Project, rows []routeRow) error {
	path := filepath.Join(p.Settings.StateDir, "mola.db")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	st, err := store.Open(path)
	if err != nil {
		return err
	}
	defer st.Close()
	return addDeliveries(ctx, st, rows)
}

// addDeliveries notes tickets that were already queued.
func addDeliveries(ctx context.Context, st *store.Store, rows []routeRow) error {
	for i, r := range rows {
		if r.Decision.State == ticket.Routed {
			var err error
			if rows[i].Delivery, err = st.Delivery(ctx, r.Decision.Flow, r.eid); err != nil {
				return err
			}
		}
	}
	return nil
}

// destination is the ROUTE column: an arrow only for tickets that will move.
func (r routeRow) destination() string {
	switch {
	case r.Decision.State != ticket.Routed && r.Decision.Flow != "":
		return r.Decision.State + " (" + r.Decision.Flow + ")"
	case r.Decision.State != ticket.Routed:
		return r.Decision.State
	case r.Delivery != nil:
		return r.Delivery.State + " (" + r.Decision.Flow + ")"
	}
	return "→ " + r.Decision.Flow
}

func (r routeRow) why() string {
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
	scan := p.Secrets()
	rows := []routeRow{newRouteRow(scan, src, t, ticket.Decide(p, t, isReady))}
	if err := openDeliveries(ctx, p, rows); err != nil {
		return err
	}
	row := rows[0]
	checks := []ruleCheck{}
	for i, r := range p.Routes {
		checks = append(checks, ruleCheck{Rule: i + 1, Match: r.Match.String(), Flow: r.Flow,
			Miss: scan.Redact(r.Match.Check(t.Type, t.Labels, t.Priority))})
	}
	if asJSON {
		return json.NewEncoder(w).Encode(struct {
			routeRow
			Rules []ruleCheck `json:"rules"`
		}{row, checks})
	}
	fmt.Fprintf(w, "%s  %s\n%s: %s\n\n", row.Ticket, displayName(row.Title), row.destination(), displayName(row.why()))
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
		if fs.NArg() > 1 {
			break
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
		if len(args) == 2 {
			return config.RemoveProject(args[1])
		}
	}
	return fmt.Errorf("usage: mola projects [add [-name NAME] [DIR] | remove NAME]")
}
