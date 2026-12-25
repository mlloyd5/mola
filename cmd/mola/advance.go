package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

const advanceUsage = `usage: mola advance <ticket> [-approve] [-yes]

Accepts the work of the finished run that holds the ticket, and sends the
ticket to the next of tickets.stages in mola.yaml: its stage label moves on,
and the run's claim and the approval are removed.
  -approve  also approve it for the flow of its next stage
  -yes      don't ask, even if the run failed
`

func advanceHelp(args []string, w io.Writer) (bool, error) {
	if len(args) == 0 {
		return true, errors.New(advanceUsage)
	}
	if args[0] == "help" || args[0] == "-h" {
		_, err := io.WriteString(w, advanceUsage)
		return true, err
	}
	return false, nil
}

// advance is one ticket's move to its next stage, as it was read.
type advance struct {
	ticket   ticketdb.Ticket
	run      *store.Run // finished, and holding the ticket
	from, to string     // stages; from is "" for a ticket with none
	did      string     // the stage that run did for a ticket with none, or ""
	next     ticket.Decision
}

func cmdAdvance(ctx context.Context, o operator, args []string) error {
	fs := newFlags("advance")
	approve := fs.Bool("approve", false, "approve it for its next flow")
	yes := fs.Bool("yes", false, "don't ask, even if the run failed")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New(advanceUsage)
	}
	if err := operatorOnly("advance"); err != nil {
		return err
	}
	if err := ticketdb.CheckMoved(o.p); err != nil {
		return err
	}
	s, err := o.tickets()
	if err != nil {
		return err
	}
	defer s.Close()
	st, err := openExisting(o.p)
	if err != nil {
		return err
	}
	if st == nil {
		return errors.New("nothing has run in this project yet, so there is no work to accept")
	}
	defer st.Close()
	a, err := readAdvance(ctx, o.p, s, st, pos[0])
	if err != nil {
		return err
	}
	if a.run.Status != store.StatusSucceeded {
		q := fmt.Sprintf("Run %s ended as %s: %s. Accept its work anyway?", a.run.ID, a.run.Status, errorText(a.run))
		if err := o.confirm(ctx, *yes, q, "accepting a run that didn't succeed", "changed"); err != nil {
			return err
		}
	}
	if err := a.do(ctx, s, st, *approve); err != nil {
		return err
	}
	return o.advanced(a, *approve)
}

// readAdvance checks that ticket id is held by a finished run and has a next
// stage, and finds where it goes there.
func readAdvance(ctx context.Context, p *config.Project, s *ticketdb.Store, st *store.Store, id string) (advance, error) {
	t, err := s.Get(ctx, id)
	if err != nil {
		return advance{}, err
	}
	a := advance{ticket: t}
	held, byRun := strings.CutPrefix(t.Assignee, ticket.ClaimPrefix)
	switch {
	case t.Status == ticketdb.StatusClosed:
		return a, fmt.Errorf("%s is closed", id)
	case t.Type == ticket.TypeEpic:
		return a, fmt.Errorf("%s is an epic, which groups tickets and never runs; advance the tickets in it", id)
	case t.Status != ticketdb.StatusInProgress:
		return a, fmt.Errorf("no run holds %s, which is %s; mola ticket start %s gives it one. A flow must claim its ticket (mola ticket claim) for advance to tell whose work it accepts", id, t.Status, id)
	case !byRun:
		return a, fmt.Errorf("%s is assigned to %s, not to a run", id, displayName(t.Assignee))
	}
	a.run, err = st.LookupRun(ctx, held)
	if err != nil || a.run.ID != held {
		return a, fmt.Errorf("%s is held by run %s, which this project has no record of; mola ticket release %s frees it", id, displayName(held), id)
	}
	if a.run.FinishedAt == nil {
		if _, end, err := giveUp(ctx, st, a.run); err != nil {
			return a, err
		} else if end != "" {
			return a, fmt.Errorf("run %s was interrupted while it worked on %s; once it has stopped, %s ends it, and then advance the ticket to accept what it did, or let it start again with mola ticket release %s", held, id, end, id)
		}
		return a, fmt.Errorf("run %s is still working on %s", held, id)
	}
	if a.from, a.to, a.did, err = nextStage(p, t.Common(), a.run); err != nil {
		return a, fmt.Errorf("%s: %w", id, err)
	}
	// What the ticket will be once it has moved.
	after := t.Common()
	after.Status, after.Assignee = ticketdb.StatusOpen, ""
	after.Labels = slices.DeleteFunc(slices.Clone(after.Labels), func(l string) bool {
		return l == p.Tickets.ApproveLabel || l == config.StageLabel+a.from
	})
	after.Labels = append(after.Labels, config.StageLabel+a.to)
	a.next, err = ticketdb.Decider(p, councilVerdicts(p))(ctx, after)
	return a, err
}

// nextStage says where t goes once run's work is accepted. A ticket with no
// stage goes to the first one, unless run already did that. Its flow tells, if
// the routes give it the first stage and no other. did is that stage then.
func nextStage(p *config.Project, t ticket.Ticket, run *store.Run) (from, to, did string, err error) {
	from, to, err = p.Tickets.NextStage(t.Labels)
	if err != nil || from != "" || run == nil {
		return from, to, "", err
	}
	at := t
	at.Council = ticket.Verdict{} // a rule that asks the council can't tell
	for i, stage := range p.Tickets.Stages {
		at.Labels = append(slices.Clone(t.Labels), config.StageLabel+stage)
		if (ticket.Decide(p, at, true).Flow == run.Flow) != (i == 0) {
			return "", to, "", nil
		}
	}
	_, next, err := p.Tickets.NextStage([]string{config.StageLabel + to})
	return "", next, to, err
}

// do moves the ticket, provided nothing changed it since it was read.
func (a advance) do(ctx context.Context, s *ticketdb.Store, st *store.Store, approve bool) error {
	flow := ""
	if approve {
		if flow = a.next.Flow; flow == "" {
			return fmt.Errorf("%s can't be approved for stage %s: %s; without -approve it moves there and waits", a.ticket.ID, a.to, a.next.Why)
		}
	}
	guard := ticket.Guard{Revision: strconv.FormatInt(a.ticket.Revision, 10)}
	if _, err := s.Advance(ctx, ticketdb.Operator, a.ticket.ID, guard, a.from, a.to, flow); err != nil {
		return err
	}
	// Its work was accepted, so nobody has to look at a failure any more.
	return st.Settle(ctx, a.ticket.ID, a.run.ID)
}

// advanced says where the ticket is now, and the command that comes next.
func (o operator) advanced(a advance, approved bool) error {
	id, from := a.ticket.ID, a.from
	if from == "" {
		from = "no stage"
	}
	o.printf("%s: %s → %s\n", id, from, a.to)
	switch {
	case a.did != "":
		o.printf("run %s did %s, the first stage: its flow was %s\n", a.run.ID, a.did, a.run.Flow)
	case a.from == "":
		o.printf("it had no stage label, and the flow %s of run %s doesn't show that %s is done; if it is, change the label with mola ticket label\n", a.run.Flow, a.run.ID, a.to)
	}
	switch {
	case approved:
		o.printf("approved for %s; mola serve runs it, or now: mola ticket start %s\n", a.next.Flow, id)
	case a.next.State == ticket.Triaging:
		o.printf("the council judges it next: mola triage %s, then mola ticket start %s\n", id, id)
	case a.next.Flow == "":
		o.printf("no route takes it there (%s); add one to mola.yaml that matches the label %s%s\n", displayName(a.next.Why), config.StageLabel, a.to)
	default:
		o.printf("approve it and run %s: mola ticket start %s\n", a.next.Flow, id)
	}
	return nil
}
