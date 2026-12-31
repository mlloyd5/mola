package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/server"
	"github.com/mlloyd5/mola/internal/store"
)

// approvable lists the tickets that the owner's settings approve now.
func approvable(ctx context.Context, p *config.Project, st *store.Store) ([]string, error) {
	list, err := server.Approvable(ctx, p, st)
	ids := []string{}
	for _, a := range list {
		ids = append(ids, a.Ticket.ID)
	}
	return ids, err
}

// acceptedTickets counts those whose accepted work the settings let Mola settle
// as soon as the project's checkout has it.
func acceptedTickets(ctx context.Context, p *config.Project, st *store.Store) (int, error) {
	if s, _ := p.SettingsNow(); st == nil || s.Autonomy.Close == nil || *s.Autonomy.Close != config.CloseAccepted {
		return 0, nil
	}
	list, err := st.PendingAcceptances(ctx)
	ids := map[string]bool{}
	for _, a := range list {
		ids[a.Ticket] = true
	}
	return len(ids), err
}

// autonomyLines say what Mola does with the project's tickets without asking.
// There are none for a project whose settings and flows don't let it do any.
func autonomyLines(p *config.Project, ids []string, accepted int) []string {
	var out []string
	if s, _ := p.SettingsNow(); s.Autonomy.Approve.Any() {
		const most = 10
		line := "Your settings approve no open ticket at the moment"
		if n := len(ids); n > 0 {
			line = fmt.Sprintf("Your settings approve %s now, and mola serve starts them: %s", countTickets(n), strings.Join(ids[:min(n, most)], ", "))
			if n > most {
				line += fmt.Sprintf(" and %d more", n-most)
			}
		}
		out = append(out, line)
	}
	if accepted > 0 {
		out = append(out, fmt.Sprintf("Mola closes %s with accepted work or moves it on, once the project's checkout has the commit, unless the ticket has changed", countTickets(accepted)))
	}
	return append(out, p.AcceptLines()...)
}

// readApprovable is approvable for a command that reads nothing else.
func readApprovable(ctx context.Context, p *config.Project) ([]string, error) {
	ids, _, err := readTickets(ctx, p)
	return ids, err
}

// readTickets opens mola.db only if the settings let Mola do something.
func readTickets(ctx context.Context, p *config.Project) (approves []string, accepted int, err error) {
	s, _ := p.SettingsNow()
	if !s.Autonomy.Approve.Any() && (s.Autonomy.Close == nil || *s.Autonomy.Close != config.CloseAccepted) {
		return []string{}, 0, nil
	}
	st, err := openExisting(p)
	if err != nil {
		return nil, 0, err
	}
	if st != nil {
		defer st.Close()
	}
	if approves, err = approvable(ctx, p, st); err != nil {
		return nil, 0, err
	}
	accepted, err = acceptedTickets(ctx, p, st)
	return approves, accepted, err
}

func readAutonomy(ctx context.Context, p *config.Project) ([]string, error) {
	ids, accepted, err := readTickets(ctx, p)
	if err != nil {
		return nil, err
	}
	return autonomyLines(p, ids, accepted), nil
}

// accepted is what an accept step said, and what became of it since.
type accepted struct {
	engine.Acceptance
	after *store.Acceptance // nil if there is no ticket to close
}

// readAccepted adds the outcome of a run's accept step to its work.
func readAccepted(ctx context.Context, st *store.Store, run string, out map[int]work) error {
	seq, step, output, err := st.AcceptStep(ctx, run)
	if err != nil || step == "" {
		return err
	}
	a, ok := engine.ParseAcceptance(output)
	if !ok {
		return nil // the step failed
	}
	after, err := st.Acceptance(ctx, run)
	if err != nil {
		return err
	}
	w := out[seq]
	w.step, w.accepted = step, &accepted{a, after}
	out[seq] = w
	return nil
}

func (a *accepted) word() string {
	if a.Accepted {
		return "accepted"
	}
	return "not accepted"
}

// why is what the owner has to know about it, in one line.
func (a *accepted) why() string {
	switch {
	case !a.Accepted:
		return "not accepted: " + strings.Join(a.Reasons, "; ")
	case a.after != nil && a.after.State == store.AcceptanceLeft:
		return "accepted, but Mola leaves the ticket to you: " + a.after.Reason
	case a.after != nil && a.after.State == store.AcceptanceDone:
		return "accepted, and Mola closed the ticket or moved it on"
	}
	return "accepted. " + a.Left
}

func (a *accepted) lines() []string {
	out := []string{fmt.Sprintf("%s: commit %.12s", a.word(), a.Commit)}
	for _, r := range a.Reasons {
		out = append(out, "reason: "+r)
	}
	for _, c := range a.Checks {
		out = append(out, "check: "+c.Name+" · "+c.Status)
	}
	if n := len(a.Low); n > 0 {
		out = append(out, count(n, "low finding")+", see the review")
	}
	if a.Accepted && a.after != nil && a.after.State != store.AcceptancePending {
		return append(out, a.why())
	}
	return append(out, "left to you: "+a.Left)
}
