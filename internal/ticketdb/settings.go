package ticketdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/ticket"
)

// What Mola does with tickets by itself, because the owner's settings.yaml
// allows it. All of it is written as Settings.

// quiet is how long a ticket must have been left alone before the settings
// approve it: whoever wrote it may still be at it.
const quiet = 2 * time.Minute

// Filer returns the ticket that a run was started for, "" for a run that had
// none. known is false if nobody can tell, as for a run that the project has no
// record of.
type Filer func(ctx context.Context, run string) (id string, known bool, err error)

// Approval is a ticket that the settings approve, for the flow it goes to.
type Approval struct {
	Ticket Ticket
	Flow   string
}

// Approvable lists the ready tickets that p's settings approve now, only those
// for flow unless that is empty. The owner's own decisions come first: a ticket
// that has the approval label, or that the operator took it from, is left alone.
func (s *Store) Approvable(ctx context.Context, p *config.Project, flow string, filer Filer) ([]Approval, error) {
	now, _ := p.SettingsNow()
	rule := now.Autonomy.Approve
	if !rule.Any() || now.USDPerDay == nil {
		return nil, nil
	}
	ready, err := s.Ready(ctx)
	if err != nil {
		return nil, err
	}
	var out []Approval
	for _, t := range ready {
		if slices.Contains(t.Labels, s.approveLabel) || !rule.Match(t.Type, t.Labels) {
			continue
		}
		if at, err := time.Parse(layout, t.UpdatedAt); err != nil || time.Since(at) < quiet {
			continue
		}
		d, err := s.decide(ctx, t.Common())
		if err != nil {
			return nil, err
		}
		if d.State != ticket.Unapproved || flow != "" && d.Flow != flow || p.Flows[d.Flow].Limits.MaxObjectiveRuns == 0 {
			continue
		}
		if ok, err := s.mayFile(ctx, t, rule.FiledByRuns, filer); err != nil {
			return nil, err
		} else if !ok {
			continue
		}
		if held, err := s.HeldBack(ctx, t.ID); err != nil {
			return nil, err
		} else if !held {
			out = append(out, Approval{t, d.Flow})
		}
	}
	return out, nil
}

// ApproveAll approves tickets that Approvable listed, each only if nothing
// changed it since. It returns the IDs of those it approved.
func (s *Store) ApproveAll(ctx context.Context, list []Approval) (ids []string, err error) {
	for _, a := range list {
		g := ticket.Guard{Revision: fmt.Sprint(a.Ticket.Revision)}
		if _, err := s.Approve(ctx, Settings, a.Ticket.ID, a.Flow, g); err == nil {
			ids = append(ids, a.Ticket.ID)
		} else if !errors.Is(err, ticket.ErrChanged) { // the next poll looks again
			return ids, err
		}
	}
	return ids, nil
}

// mayFile reports whether t was filed by someone whose tickets may be approved:
// the operator, or with runs also a run, unless that worked on a ticket that
// isn't the operator's own. Otherwise runs could go on filing work for each
// other without end.
func (s *Store) mayFile(ctx context.Context, t Ticket, runs bool, filer Filer) (bool, error) {
	if t.CreatedBy == Operator.String() || !runs {
		return t.CreatedBy == Operator.String(), nil
	}
	var from []string
	for _, l := range t.Links {
		if l.Kind == DiscoveredFrom {
			from = append(from, l.Other)
		}
	}
	// A run need not claim its ticket, and can name another one.
	if run, ok := strings.CutPrefix(t.CreatedBy, ticket.ClaimPrefix); ok {
		id, known, err := filer(ctx, run)
		if err != nil || !known {
			return false, err
		}
		if id != "" {
			from = append(from, id)
		}
	}
	for _, id := range from {
		var by string
		err := s.db.QueryRowContext(ctx, `SELECT coalesce((SELECT created_by FROM tickets WHERE id = ?), '')`, id).Scan(&by)
		if err != nil || by != Operator.String() {
			return false, err
		}
	}
	return true, nil
}

// HeldBack reports whether the operator took the approval from a ticket and
// nobody gave it another since. An apply of its plan, or an advance, also takes
// it away, but doesn't mean no.
func (s *Store) HeldBack(ctx context.Context, id string) (bool, error) {
	events, err := s.Events(ctx, id)
	if err != nil {
		return false, err
	}
	for _, e := range slices.Backward(events) {
		var d struct{ Label, Plan string }
		if e.Kind != "label" && e.Kind != "unlabel" || json.Unmarshal(e.Data, &d) != nil || d.Label != s.approveLabel {
			continue
		}
		if e.Kind == "unlabel" && d.Plan != "" {
			continue
		}
		return e.Kind == "unlabel" && e.Actor == Operator.String(), nil
	}
	return false, nil
}

// TakeBack lets a ticket that the settings approved start again after run, which
// got it as event, was ended: with a note that says why, it releases the ticket
// if the run holds it. If the run ended before its claim, the note is enough,
// since every change makes a new event. It reports whether it did either.
func (s *Store) TakeBack(ctx context.Context, id, run, event, note string) (bool, error) {
	t, err := s.Get(ctx, id)
	if err != nil || t.ApprovedBy != Settings.String() {
		return false, err
	}
	kind, change := "release", release(Settings, id, note)
	switch {
	case holds(Actor{Run: run}, &t):
	case t.Status == StatusOpen && s.Source().EventID(t.Common()) == event:
		kind, change = "note", func(*sql.Tx, *Ticket) (map[string]any, error) { return map[string]any{"note": note}, nil }
	default:
		return false, nil
	}
	_, err = s.change(ctx, id, ticket.Guard{Revision: fmt.Sprint(t.Revision)}, Settings, kind, []string{note}, change)
	return err == nil, err
}

// Accepted is work that Mola verified, on a ticket that the run still holds.
type Accepted struct {
	Run, Commit string
	Reviewed    bool // otherwise the ticket can only move to its next stage
	// Allowed is asked last, when nothing else is in the way. Its error stops the
	// change and is returned as it is.
	Allowed func() error
	// Next is the stage after the ticket's, as ticket.NextStage gives it.
	Next func(ticket.Ticket) (from, to string, err error)
}

// LeftError says why a ticket is left to the operator.
type LeftError struct{ Why string }

func (e *LeftError) Error() string { return e.Why }

func left(format string, args ...any) error { return &LeftError{fmt.Sprintf(format, args...)} }

// asClaimed returns a ticket if it is as run got it, or a LeftError. done says that
// Settings have already accepted the work of run, and did is the stage then.
func (s *Store) asClaimed(ctx context.Context, tx *sql.Tx, id, run string) (t Ticket, did string, done bool, err error) {
	// Any other error, such as a busy database, is no reason to give up.
	var there bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tickets WHERE id = ?)`, id).Scan(&there); err != nil {
		return t, "", false, dbError(err)
	} else if !there {
		return t, "", false, left("%v", s.noTicket(id))
	}
	if t, err = s.get(ctx, tx, id); err != nil {
		return t, "", false, err
	}
	var how string
	err = tx.QueryRowContext(ctx, `SELECT coalesce((SELECT json_extract(data, '$.stage_to') FROM ticket_events e WHERE e.ticket_id = ?1 AND `+byRun+`), ''),
		coalesce((SELECT kind FROM ticket_events e WHERE e.ticket_id = ?1 AND `+byRun+`), '')`, id, Settings.String(), run).Scan(&did, &how)
	if err != nil || how != "" {
		return t, did, how != "", err
	}
	if !holds(Actor{Run: run}, &t) {
		return t, "", false, left("run %s no longer holds it: it is %s", run, t.Status)
	}
	var kind, by string
	err = tx.QueryRowContext(ctx, `WITH claim(at) AS (SELECT max(revision) FROM ticket_events WHERE ticket_id = ?1 AND kind = 'claim' AND actor = ?2)
		SELECT coalesce((SELECT 'claim' FROM claim WHERE at IS NULL), min(kind), ''), coalesce(min(actor), '') FROM (
			SELECT kind, actor FROM ticket_events, claim WHERE ticket_id = ?1 AND revision > claim.at
			AND kind IN ('edit', 'label', 'unlabel', 'link', 'unlink') ORDER BY revision LIMIT 1)`,
		id, Actor{Run: run}.String()).Scan(&kind, &by)
	switch {
	case err != nil:
		return t, "", false, err
	case kind == "claim":
		return t, "", false, left("run %s has not claimed it", run)
	case kind != "":
		return t, "", false, left("it changed after run %s claimed it (%s by %s)", run, kind, by)
	}
	return t, "", false, nil
}

// Held reports whether run holds the ticket id. Nobody holds one that is gone.
func (s *Store) Held(ctx context.Context, id, run string) (held bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tickets WHERE id = ? AND status = ? AND assignee = ?)`,
		id, StatusInProgress, Actor{Run: run}.String()).Scan(&held)
	return held, dbError(err)
}

// Deliverable returns a LeftError if the work of a run must not leave the computer
// for its ticket: it has a next stage, or it isn't as the run got it. a needs no
// Allowed.
func (s *Store) Deliverable(ctx context.Context, id string, a Accepted) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return dbError(err)
	}
	defer tx.Rollback()
	t, _, done, err := s.asClaimed(ctx, tx, id, a.Run)
	if err != nil {
		return err
	}
	if done {
		return left("the work of run %s was accepted before", a.Run)
	}
	_, stage, err := a.Next(t.Common())
	switch {
	case errors.Is(err, config.ErrLastStage) || errors.Is(err, config.ErrNoStages):
		return nil
	case err != nil:
		return left("%v", err)
	}
	return left("its work isn't done: the next stage is %s. Once you have merged this one, push it too, or Mola can't deliver the last one", stage)
}

// Accept closes the ticket of accepted work, or moves it to its next stage. The
// ticket must be as the run got it: if someone has edited, labelled or linked
// it since the claim, the work may be for something else, and a LeftError
// leaves it to the operator. All of it is one transaction. If Settings have done
// it for this run before, there is nothing to do. It returns the stage, or ""
// for a ticket that was closed.
func (s *Store) Accept(ctx context.Context, id string, a Accepted) (stage string, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", dbError(err)
	}
	defer tx.Rollback()
	t, did, done, err := s.asClaimed(ctx, tx, id, a.Run)
	if err != nil || done {
		return did, err
	}
	from, stage, err := a.Next(t.Common())
	event, note := "release", fmt.Sprintf("Mola accepted run %s at commit %.12s, as your settings allow", a.Run, a.Commit)
	change := func(_ *sql.Tx, t *Ticket) (map[string]any, error) { return s.advance(t, from, stage) }
	switch {
	case errors.Is(err, config.ErrLastStage) || errors.Is(err, config.ErrNoStages):
		if !a.Reviewed {
			return "", left("nobody reviewed the work, so only you can close it")
		}
		event, stage, change = "close", "", closeWith(ctx, false, "")
	case err != nil:
		return "", left("%v", err)
	}
	if err := s.scan(note, a.Run, stage); err != nil {
		return "", left("%v", err)
	}
	_, err = s.changeIn(ctx, tx, id, ticket.Guard{}, Settings, event, func(tx *sql.Tx, t *Ticket) (map[string]any, error) {
		data, err := change(tx, t)
		if err != nil {
			return nil, err
		}
		data["run"], data["commit"] = a.Run, a.Commit
		return withNote(data, note), nil
	})
	var children *OpenChildrenError
	if errors.As(err, &children) {
		return "", left("%v", err)
	}
	if err != nil {
		return "", err
	}
	if err := a.Allowed(); err != nil {
		return "", err
	}
	return stage, tx.Commit()
}

// byRun finds the event with which Settings accepted a run's work.
const byRun = `e.actor = ?2 AND e.kind IN ('close', 'release') AND json_extract(e.data, '$.commit') IS NOT NULL AND json_extract(e.data, '$.run') = ?3 LIMIT 1`
