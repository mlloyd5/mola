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

// autonomyLines say what Mola does with the project's tickets without asking.
// There are none for a project whose settings and flows don't let it do any.
func autonomyLines(p *config.Project, ids []string) []string {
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
	return append(out, p.AcceptLines()...)
}

// readApprovable is approvable for a command that reads nothing else.
func readApprovable(ctx context.Context, p *config.Project) ([]string, error) {
	st, err := openExisting(p)
	if err != nil {
		return nil, err
	}
	if st != nil {
		defer st.Close()
	}
	return approvable(ctx, p, st)
}

func readAutonomy(ctx context.Context, p *config.Project) ([]string, error) {
	ids, err := readApprovable(ctx, p)
	if err != nil {
		return nil, err
	}
	return autonomyLines(p, ids), nil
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
