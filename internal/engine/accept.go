package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/proc"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/workspace"
)

// Settler closes or advances the tickets of accepted work, as far as the
// owner's settings allow it by now. Before that, it brings the project's checkout
// up to date with what a run has merged on origin.
type Settler interface {
	Settle(context.Context) error
	// Deliverable says why the work of run must not leave this computer for its
	// ticket, or "". It must not before the last stage.
	Deliverable(ctx context.Context, run, ticket string) (why string, err error)
}

// verdict is what verify found out about a commit.
type verdict struct {
	commit  string
	review  *ReviewState // nil without one
	checks  []acceptCheck
	reasons []string // why the work can't be accepted; none if it can

	delivery *Delivery // nil if the settings allow none
}

type acceptCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // as in store.HookResult
	Output string `json:"output,omitempty"`
}

func (v *verdict) refuse(format string, args ...any) {
	v.reasons = append(v.reasons, fmt.Sprintf(format, args...))
}

// Acceptance is the output of an accept step.
type Acceptance struct {
	Accepted bool            `json:"accepted"`
	Commit   string          `json:"commit"`
	Reasons  []string        `json:"reasons"`
	Checks   []acceptCheck   `json:"checks"`
	Low      []store.Finding `json:"low"`
	Left     string          `json:"left"` // what the owner still has to do
	Delivery *Delivery       `json:"delivery,omitempty"`
}

// ParseAcceptance reads the output of an accept step.
func ParseAcceptance(output string) (a Acceptance, ok bool) {
	return a, json.Unmarshal([]byte(output), &a) == nil
}

// execAccept looks whether the committed work in a directory is good. That it
// isn't is no failure of the run: its ticket waits for the owner.
func (e *Engine) execAccept(ctx context.Context, st *config.Step, rs *runState) (stepResult, error) {
	fail := func(err error) (stepResult, error) { return stepResult{}, fmt.Errorf("step %s: %w", st.ID, err) }
	dir, err := e.resolveWorkdir(st.ID, st.Accept.Workdir, rs.ctx)
	if err != nil {
		return fail(err)
	}
	ctx = rs.trust.Begin(ctx, false, dir, e.Project.Dir)
	v, err := e.verify(ctx, st, rs, dir)
	if err != nil {
		return fail(err)
	}
	a := Acceptance{Accepted: len(v.reasons) == 0, Commit: v.commit, Reasons: append([]string{}, v.reasons...), Checks: append([]acceptCheck{}, v.checks...), Low: []store.Finding{}}
	if v.review != nil {
		a.Low = append(a.Low, v.review.Low...)
	}
	if a.Accepted {
		v.delivery = e.deliver(ctx, st, rs, dir, v)
		a.Delivery = v.delivery
		if v.delivery != nil { // the record of a push must not get lost
			ctx = context.WithoutCancel(ctx)
		}
	}
	rs.accepted = nil
	if a.Accepted {
		rs.accepted = v
	}
	if a.Left, err = e.left(ctx, rs, a.Accepted, v); err != nil {
		if v.delivery == nil {
			return fail(err)
		}
		a.Left = "Look at the project's checkout: Mola could not (" + e.Store.Secrets.Redact(oneLine(err.Error())) + ")."
	}
	out, err := json.Marshal(a)
	return stepResult{output: string(out)}, err
}

// verify is all that decides whether the work in dir can be accepted. An error
// means that nobody can tell. Everything is about one commit, read once.
func (e *Engine) verify(ctx context.Context, st *config.Step, rs *runState, dir string) (*verdict, error) {
	if err := e.sameRepository(ctx, dir); err != nil {
		return nil, err
	}
	commit, dirty, err := workspace.StrictRevision(ctx, dir, e.Project.Settings.StateDir)
	if err != nil {
		return nil, err
	}
	if commit == "" {
		return nil, fmt.Errorf("%s has no commit yet", dir)
	}
	v := &verdict{commit: commit}
	if dirty {
		v.refuse("the checkout has changes that aren't committed")
	}
	if stale := e.Project.Stale(rs.flow); len(stale) > 0 {
		v.refuse("changed since Mola loaded them: %s", strings.Join(stale, ", "))
	}
	base := "" // of what the search for changed control files covers
	if name := st.Accept.Review; name != "" {
		state := rs.ctx.Steps[name]
		if state == nil || len(state.Reviews) == 0 {
			v.refuse("review step %s has not run", name)
			return v, nil
		}
		v.review = &state.ReviewState
		v.checkReview(name)
		for _, r := range state.Reviews {
			base = cmp.Or(base, r.Base)
		}
		if base == "" { // no reviewer got to work
			return v, nil
		}
	}
	start, err := e.startOf(ctx, rs, commit)
	if err != nil {
		return nil, err
	}
	// An earlier run may have left commits on a branch that the project's checkout
	// doesn't have yet. A review can cover those too.
	old, err := workspace.InHistory(ctx, dir, commit, rs.tips)
	if err != nil {
		return nil, err
	}
	switch {
	case old:
		v.refuse("the run committed nothing in %s; if it worked in another directory, name that as workdir in accept", dir)
		return v, nil
	case base != "":
		// A second round may have looked only at what came after the first.
		all, err := workspace.Contains(ctx, dir, start, base)
		if err != nil {
			return nil, err
		}
		if !all {
			v.refuse("the review covers only the commits since %.12s, and the run began at %.12s", base, start)
			base = start
		}
	default:
		base = start
	}
	changed, err := e.guarded(ctx, rs, dir, base, commit)
	if err != nil {
		return nil, err
	}
	if changed != "" {
		v.refuse("the commits change %s", changed)
	}
	// These would check with files that nobody has approved.
	if dirty || changed != "" || len(e.Project.Stale(rs.flow)) > 0 {
		return v, nil
	}
	if err := e.runChecks(ctx, st, rs, dir, v); err != nil {
		return nil, err
	}
	now, dirty, err := workspace.StrictRevision(ctx, dir, e.Project.Settings.StateDir)
	if err != nil {
		return nil, err
	}
	if now != commit || dirty {
		v.refuse("the checkout changed while Mola checked it")
	}
	if stale := e.Project.Stale(rs.flow); len(stale) > 0 {
		v.refuse("changed since Mola loaded them: %s", strings.Join(stale, ", "))
	}
	return v, nil
}

// sameRepository refuses a directory whose commits can never get into the
// project's checkout.
func (e *Engine) sameRepository(ctx context.Context, dir string) error {
	work, err := workspace.CommonDir(ctx, dir)
	if err != nil {
		return fmt.Errorf("accept needs a Git checkout: %w", err)
	}
	if own, err := workspace.CommonDir(ctx, e.Project.Dir); err != nil || own != work {
		return fmt.Errorf("accept works only in the project's own repository, and %s is not a checkout of it", dir)
	}
	return nil
}

// startOf is where the commits of a run begin: at what the project's checkout
// was at when the run started.
func (e *Engine) startOf(ctx context.Context, rs *runState, commit string) (string, error) {
	if rs.projectHead == "" {
		return "", errors.New("the project had no commit when the run started, so Mola can't tell what the run did")
	}
	return workspace.MergeBase(ctx, e.Project.Dir, rs.projectHead, commit)
}

// guarded names the control files, and those that an agent of the flow has under
// protect, that differ between two commits. A script that a check runs from the
// workdir is a control file here, since the checks run in dir.
func (e *Engine) guarded(ctx context.Context, rs *runState, dir, from, to string) (string, error) {
	r := workspace.Rules{Project: e.Project.Dir, State: e.Project.Settings.StateDir, Workdir: dir, Control: e.Project.ControlFiles()}
	if file := e.Project.SettingsFile(); file != "" {
		r.Files = []string{file}
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		for _, script := range e.Project.WorkdirScripts() {
			r.Files = append(r.Files, filepath.Join(real, script))
		}
	}
	for _, name := range e.Project.FlowAgents(rs.flow) {
		r.Protect = append(r.Protect, e.Project.Agents[name].Protect...)
	}
	changes, err := r.Committed(ctx, from, to)
	if err != nil || len(changes) == 0 {
		return "", err
	}
	return listChanges(changes, map[string]string{workspace.ChangeProtected: "protected files", workspace.ChangeControl: "control files"}), nil
}

// checkReview adds what the review step leaves open. The reviewers' own verdict
// doesn't count, since they are asked for needs-attention for a low finding too.
func (v *verdict) checkReview(step string) {
	for _, r := range v.review.Reviews {
		who := fmt.Sprintf("review step %s: %s", step, r.Agent)
		switch {
		case !r.Complete:
			v.refuse("%s gave no complete review: %s", who, cmp.Or(lastLine(r.Detail), "no reason was given"))
		case r.Base == "":
			v.refuse("%s did not review commits", who)
		case r.Head != v.commit:
			v.refuse("%s reviewed commit %.12s, and the work is at %.12s", who, r.Head, v.commit)
		case r.Dirty:
			v.refuse("%s reviewed a checkout with changes that weren't committed", who)
		}
	}
	for _, f := range slices.Concat(v.review.Critical, v.review.High, v.review.Medium) {
		v.refuse("%s finding %d: %s (%s)", f.Severity, f.ID, f.Title, f.Location())
	}
	for _, f := range v.review.Invalid {
		v.refuse("finding %d is about something that isn't there, so look yourself: %s (%s)", f.ID, f.Title, f.Location())
	}
}

// runChecks runs the step's checks and the ticket's own. One that fails, hangs
// or can't start is a reason. Only a run that is stopped meanwhile is an error.
func (e *Engine) runChecks(ctx context.Context, st *config.Step, rs *runState, dir string, v *verdict) error {
	names := slices.Clone(st.Accept.Checks)
	if own, _ := rs.ctx.Event["check"].(string); strings.TrimSpace(own) != "" && !slices.Contains(names, strings.TrimSpace(own)) {
		names = append(names, strings.TrimSpace(own))
	}
	h := &callHooks{e: e, rs: rs, tctx: rs.ctx, dir: dir}
	// Empty, or an outer run's values would show through.
	env := append(e.env(st.ID, rs), "MOLA_WORKDIR="+dir, "MOLA_AGENT=", "MOLA_HOOK_ATTEMPT=1", "MOLA_HOOK_ON="+config.After, "MOLA_OUTPUT_FILE=")
	for _, name := range names {
		use := config.HookUse{Hook: config.Hook{Check: name}, On: config.After}
		cmd, timeout, err := e.Project.HookCommand(use.Hook, name)
		if err != nil {
			v.checks = append(v.checks, acceptCheck{name, store.HookBroken, err.Error()})
			v.refuse("check %s could not run: %v", name, err)
			continue
		}
		r, err := proc.Run(ctx, proc.Cmd{Name: "sh", Args: []string{"-c", cmd}, Dir: dir, Timeout: timeout, Env: append(env[:len(env):len(env)], "MOLA_HOOK="+name)})
		status, _, said := h.verdict(ctx, use, name, timeout, r, err)
		e.Log.Info("accept check", "run", rs.ctx.RunID, "check", name, "status", status)
		if status == store.HookCancelled {
			return err
		}
		v.checks = append(v.checks, acceptCheck{name, status, said})
		switch status {
		case store.HookRefused:
			v.refuse("check %s failed: %s", name, lastLine(said))
		case store.HookBroken:
			v.refuse("check %s is broken: %s", name, lastLine(said))
		}
	}
	return nil
}

func lastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return truncateStr(strings.TrimSpace(lines[len(lines)-1]), 300)
}

// left says in one sentence what remains for the owner.
func (e *Engine) left(ctx context.Context, rs *runState, accepted bool, v *verdict) (string, error) {
	id := e.ticketOf(rs)
	if !accepted {
		if id == "" {
			return "Look at the reasons and decide what to do with the work.", nil
		}
		return fmt.Sprintf("Ticket %s waits for you: look at the reasons, then accept the work yourself or send it back.", id), nil
	}
	head, err := workspace.Head(ctx, e.Project.Dir)
	if err != nil {
		return "", err
	}
	there := false
	if head != "" {
		if there, err = workspace.Contains(ctx, e.Project.Dir, head, v.commit); err != nil {
			return "", err
		}
	}
	merge := fmt.Sprintf("merge commit %.12s into the project's checkout", v.commit)
	s, _ := e.Project.SettingsNow()
	closes := s.Autonomy.Close != nil && *s.Autonomy.Close == config.CloseAccepted && (v.review != nil || len(e.Project.Tickets.Stages) > 0)
	if d := v.delivery; d.merged() {
		const update = "Mola brings the project's checkout up to date after the run"
		switch {
		case id == "":
			return "Nothing: " + update + ".", nil
		case closes:
			return fmt.Sprintf("Nothing: %s, and then takes care of ticket %s.", update, id), nil
		}
		return fmt.Sprintf("Please accept the work of ticket %s. %s.", id, update), nil
	} else if d != nil && d.As == config.DeliverPR {
		// After a squash, no checkout ever has the commit.
		merge = "merge " + d.URL + " with a merge commit, and pull that into the project's checkout"
	} else if d != nil && d.Commit != "" {
		merge = fmt.Sprintf("pull if %s on origin has commit %.12s by now, or else %s", d.Base, d.Commit, merge)
	}
	switch {
	case id == "" && there:
		return "Nothing: the project's checkout has the work.", nil
	case id == "":
		return "Please " + merge + ".", nil
	case closes && there:
		return fmt.Sprintf("Nothing, unless Mola leaves ticket %s to you after all.", id), nil
	case closes:
		return fmt.Sprintf("Please %s; Mola then takes care of ticket %s.", merge, id), nil
	case there:
		return fmt.Sprintf("Please accept the work of ticket %s.", id), nil
	}
	return fmt.Sprintf("Please %s, and accept the work of ticket %s.", merge, id), nil
}

// ticketOf is the ticket that a run of a ticket flow is for, or "".
func (e *Engine) ticketOf(rs *runState) string {
	if rs.flow.Trigger.Type != config.TriggerTicket {
		return ""
	}
	id, _ := rs.ctx.Event[config.TicketField].(string)
	return id
}

// acceptance is the accepted work of a run that Mola still has something to do
// for, or nil: a ticket can follow it, or the project's checkout has to. It is saved
// together with the end of the run, or a crash between the two would leave the
// ticket waiting for good.
func (e *Engine) acceptance(ctx context.Context, rs *runState, v *verdict, d *Delivery) *store.Acceptance {
	id := e.ticketOf(rs)
	if id == "" && (d == nil || d.Commit == "") {
		return nil
	}
	head, err := workspace.Head(context.WithoutCancel(ctx), e.Project.Dir)
	if err != nil { // it is only for the record
		e.Log.Warn("find the project's commit", "run", rs.ctx.RunID, "err", err)
	}
	a := &store.Acceptance{RunID: rs.ctx.RunID, Ticket: id, Commit: v.commit, ProjectHead: head, Reviewed: v.review != nil}
	if d != nil && d.Commit != "" { // on origin, or perhaps
		a.Merged, a.Base = d.Commit, d.Base
	}
	return a
}

// settle lets the ticket of accepted work follow. The run is over, so nothing
// here can fail it, and what fails is tried again before the next poll.
func (e *Engine) settle(ctx context.Context, a *store.Acceptance) {
	if e.Settler == nil {
		return
	}
	if err := e.Settler.Settle(context.WithoutCancel(ctx)); err != nil {
		e.Log.Warn("the work was accepted, but the project's checkout or the ticket has not followed yet", "run", a.RunID, "ticket", a.Ticket, "err", err)
	}
}

// writeReviewDiff writes what the commits since st.ReviewBase change in the
// checkout that st's reviewers work in, for them to review.
func (e *Engine) writeReviewDiff(ctx context.Context, st *config.Step, rs *runState) (path, base, head string, err error) {
	name, err := render(st.ID+".review_base", st.ReviewBase, rs.ctx)
	if err != nil {
		return "", "", "", fmt.Errorf("review_base: %w", err)
	}
	if name = strings.TrimSpace(name); name == "" {
		return "", "", "", errors.New("review_base is empty")
	}
	dir, err := e.resolveWorkdir(st.ID, e.Project.ReviewDir(st), rs.ctx)
	if err != nil {
		return "", "", "", err
	}
	ctx = rs.trust.Begin(ctx, false, dir)
	var dirty bool
	head, dirty, err = workspace.StrictRevision(ctx, dir, e.Project.Settings.StateDir)
	switch {
	case err != nil:
		return "", "", "", fmt.Errorf("review_base: %w", err)
	case head == "":
		return "", "", "", fmt.Errorf("review_base needs a Git checkout with a commit, and %s is none", dir)
	case dirty:
		return "", "", "", fmt.Errorf("review_base: %s has changes that aren't committed, which the reviewers would not see; commit them in an earlier step", dir)
	}
	if base, err = workspace.MergeBase(ctx, dir, name, head); err != nil {
		return "", "", "", fmt.Errorf("review_base: %w", err)
	}
	diff, err := workspace.DiffBetween(ctx, dir, base, head)
	switch {
	case err != nil:
		return "", "", "", fmt.Errorf("review_base: %w", err)
	case diff == "":
		return "", "", "", fmt.Errorf("review_base: no commit since %s changes anything, so there is nothing to review", name)
	}
	path = filepath.Join(rs.ctx.RunDir, fmt.Sprintf("%03d-%s.diff", rs.ctx.Iteration, st.ID))
	return path, base, head, writeArtifact(path, e.Store.Secrets.Redact(diff+"\n"))
}
