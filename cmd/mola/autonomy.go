package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/server"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/workspace"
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
		out = append(out, fmt.Sprintf("Mola closes %s with accepted work or moves it on, as soon as the project's checkout has the commit", countTickets(accepted)))
	}
	return append(out, p.AcceptLines()...)
}

// deliverWarnings say why Mola could deliver no accepted work now, although the
// settings allow it. They ask only the repository on this computer.
func deliverWarnings(ctx context.Context, p *config.Project) []string {
	how := p.Delivers()
	if how == config.Never {
		return nil
	}
	const key = "autonomy.deliver: "
	var out []string
	if how == config.DeliverMerge {
		if err := workspace.CanMergeTree(ctx); err != nil {
			out = append(out, key+err.Error())
		}
	}
	origin, err := workspace.Origin(ctx, p.Dir)
	switch {
	case err != nil:
		return append(out, key+"Mola can't push: "+err.Error())
	case origin.Push == "":
		return append(out, key+"the project has no remote origin, so nothing can be pushed")
	}
	if how == config.DeliverPR && engine.IsDirectory(ctx, p.Dir, origin.Push) {
		return append(out, key+"origin is a directory, and only GitHub has pull requests, so nothing can be pushed")
	}
	switch text, err := workspace.Unpushed(ctx, p.Dir); {
	case err != nil:
		out = append(out, key+"Mola can't compare the project with origin: "+err.Error())
	case text != "":
		out = append(out, key+"nothing can be pushed now: "+text)
	}
	return out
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
	list, err := server.Accepted(ctx, p, st)
	return approves, len(list), err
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
	case a.after != nil && a.after.State == store.AcceptanceLeft && a.after.Ticket == "":
		return "accepted, but perhaps not merged: " + a.after.Reason
	case a.after != nil && a.after.State == store.AcceptanceLeft:
		return "accepted, but Mola leaves the ticket to you: " + a.after.Reason
	case a.after != nil && a.after.State == store.AcceptanceDone && a.after.Ticket == "":
		return "accepted, and merged into the project's checkout too"
	case a.after != nil && a.after.State == store.AcceptanceDone:
		return "accepted, and Mola closed the ticket or moved it on"
	case a.after != nil && a.after.Merged != "" && a.after.Reason != "":
		return "accepted and " + waits(*a.after)
	}
	if a.Delivery != nil && a.Delivery.Reason != "" {
		return "accepted. " + a.Left + " " + a.Delivery.String()
	}
	return "accepted. " + a.Left
}

// waits is for a merge on origin that the project's checkout doesn't have yet. The
// reason is from the last poll, which can be long ago.
func waits(a store.Acceptance) string {
	const out = "merged, waiting for your checkout: "
	switch {
	case a.Reason == server.Unseen:
		return fmt.Sprintf("perhaps merged into %s on origin as %.12s: %s", a.Base, a.Merged, a.Reason)
	case a.Reason == "":
		return out + "mola serve updates it, or run git pull --ff-only"
	case strings.Contains(a.Reason, "git pull"):
		return out + a.Reason
	}
	return out + a.Reason + "; then mola serve updates it, or run git pull --ff-only"
}

// perhaps says that a run which didn't end well may have merged its work before
// that, or "". Its ticket must not be done again then.
func (o operator) perhaps(r routeRow) string {
	a := r.after
	if a == nil || a.State != store.AcceptancePending || a.Merged == "" {
		return ""
	}
	then := o.accept(r)
	if o.closes() {
		then = "Mola takes care of the ticket"
	}
	return fmt.Sprintf("it may have merged its work into %s on origin as %.12s: run git pull, and if that is there, %s. Only if it isn't, ", a.Base, a.Merged, then)
}

// closes reports whether the settings let Mola close the tickets of accepted work.
func (o operator) closes() bool {
	s, _ := o.p.SettingsNow()
	return s.Autonomy.Close != nil && *s.Autonomy.Close == config.CloseAccepted
}

// next is what the owner has to do about finished work. Closing its ticket too
// early would start the next one without it.
func (o operator) next(r routeRow) string {
	switch a := r.after; {
	case a == nil || a.State != store.AcceptancePending:
	case o.closes():
		return r.accepted
	case a.Merged != "" && a.Reason != "":
		return r.accepted + "; after that " + o.accept(r)
	}
	return "check it with mola show " + r.run.ID + ", then " + o.accept(r)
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
	if a.Delivery != nil {
		out = append(out, "delivery: "+a.Delivery.String())
	}
	if a.Accepted && a.after != nil && (a.after.State != store.AcceptancePending || a.after.Reason != "") {
		return append(out, a.why())
	}
	return append(out, "left to you: "+a.Left)
}
