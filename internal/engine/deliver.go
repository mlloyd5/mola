package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/printable"
	"github.com/mlloyd5/mola/internal/workspace"
)

// This file pushes accepted work, if the owner's settings allow it. A push can't
// be taken back, so every doubt ends in pushing nothing, or in a pull request
// where only the merge is in doubt.

// Delivery is what became of accepted work that the settings let Mola deliver.
type Delivery struct {
	As     string `json:"as,omitempty"`     // config.DeliverPR or DeliverMerge, "" if neither worked
	Base   string `json:"base,omitempty"`   // origin's default branch
	Commit string `json:"commit,omitempty"` // the merge, which is on Base now
	Branch string `json:"branch,omitempty"` // that was pushed
	URL    string `json:"url,omitempty"`    // of the pull request
	Reason string `json:"reason,omitempty"` // why it isn't what the settings ask for
}

func (d *Delivery) merged() bool { return d != nil && d.As == config.DeliverMerge }

// onlyPR is why there is no merge, although the work can go in a pull request.
type onlyPR struct{ error }

// unsure is a push of which nobody knows whether it arrived.
type unsure struct{ error }

// oneDelivery keeps the flows of one serve out of each other's way: each merge
// moves the branch that the others would push to.
var oneDelivery sync.Mutex

type delivery struct {
	Delivery
	e     *Engine
	st    *config.Step
	rs    *runState
	v     *verdict
	dir   string              // where the checks ran
	tree  *workspace.Checkout // that holds dir
	net   workspace.Network
	gh    *github // nil if origin is a directory
	tip   string  // of Base on origin
	start string  // where the review begins
	now   workspace.Remote
}

// deliver pushes what v found good, or returns nil if the settings say never.
func (e *Engine) deliver(ctx context.Context, st *config.Step, rs *runState, dir string, v *verdict) *Delivery {
	want := e.allowed().Delivers()
	if want == config.Never {
		return nil
	}
	oneDelivery.Lock()
	defer oneDelivery.Unlock()
	d := &delivery{e: e, st: st, rs: rs, v: v, dir: dir,
		net: workspace.Network{Dir: e.Project.Dir, Trust: &rs.trust, Timeout: stepTimeout(st)}}
	var reasons []string
	err := d.prepare(ctx)
	if err == nil && want == config.DeliverMerge {
		var pr onlyPR
		if err = d.merge(ctx); errors.As(err, &pr) {
			reasons, want, err = append(reasons, "no merge: "+pr.Error()), config.DeliverPR, nil
		}
	}
	if err == nil && want == config.DeliverPR {
		err = d.pullRequest(ctx)
	}
	if err != nil {
		reasons = append(reasons, err.Error())
	}
	d.Reason = e.Store.Secrets.Redact(strings.Join(reasons, ". "))
	e.Log.Info("deliver", "run", rs.ctx.RunID, "as", d.As, "base", d.Base, "commit", d.Commit, "url", d.URL, "reason", d.Reason)
	return &d.Delivery
}

// prepare finds out whether the work may leave this computer at all. It asks
// nobody before it knows whom.
func (d *delivery) prepare(ctx context.Context) error {
	if d.v.review == nil {
		return errors.New("accept names no review")
	}
	if id := d.e.ticketOf(d.rs); id != "" {
		if d.e.Settler == nil {
			return errors.New("Mola can't look at the ticket")
		}
		why, err := d.e.Settler.Deliverable(ctx, d.rs.ctx.RunID, id)
		if err != nil {
			return fmt.Errorf("look at ticket %s: %w", id, err)
		}
		if why != "" {
			return fmt.Errorf("ticket %s: %s", id, why)
		}
	}
	if err := d.findTree(ctx); err != nil {
		return err
	}
	if err := d.findOrigin(ctx); err != nil {
		return err
	}
	if err := d.fetch(ctx); err != nil {
		return err
	}
	return d.checkOutgoing(ctx)
}

// findTree finds the worktree of this run that the work is in. In the project's own
// checkout there can be anything.
func (d *delivery) findTree(ctx context.Context) error {
	root, err := workspace.Root(ctx, d.dir)
	if err != nil {
		return err
	}
	for _, state := range d.rs.ctx.Steps {
		for _, b := range state.Branches {
			if b.checkout == nil {
				continue
			}
			if rel, ok := b.checkout.In(root); ok && rel == "." {
				d.tree = b.checkout
			}
		}
	}
	if d.tree == nil {
		return errors.New("the work isn't in a worktree that this run made, so Mola can't tell what else would be pushed")
	}
	switch at, err := d.tree.OnBranch(ctx); {
	case err != nil:
		return err
	case at != d.v.commit:
		return errors.New("the checkout changed after Mola checked it")
	}
	return nil
}

// findOrigin looks whether origin is still what it was when the run started, and
// one that Mola may push to.
func (d *delivery) findOrigin(ctx context.Context) error {
	was := d.rs.origin
	if was == nil {
		return errors.New("when the run started, your settings didn't allow it yet, or Mola could not read the address of origin")
	}
	var err error
	if d.now, err = workspace.Origin(ctx, d.e.Project.Dir); err != nil {
		return err
	}
	if now := d.now; now.Push != was.Push || now.Fetch != was.Fetch || now.Config != was.Config {
		return errors.New("what Git's config says about origin changed during the run")
	}
	top, err := workspace.Root(ctx, d.e.Project.Dir)
	if err != nil {
		return err
	}
	to, err := placeOf(ctx, top, d.now.Push)
	if err != nil {
		return err
	}
	from, err := placeOf(ctx, top, d.now.Fetch)
	if err != nil {
		return err
	}
	if !to.same(from) {
		return errors.New("origin pushes to another repository than it fetches from")
	}
	if to.dir == "" {
		d.gh, err = newGitHub(ctx, to, d.e.Project.Dir, d.net.Timeout)
	}
	return err
}

// fetch asks origin where its default branch is. What the run started from must be
// in there: then all that would be pushed is work of this run, and reviewed.
func (d *delivery) fetch(ctx context.Context) (err error) {
	if d.Base == "" {
		if d.Base, err = d.net.DefaultBranch(ctx); err != nil {
			return err
		}
	}
	if d.tip, err = d.net.Fetch(ctx, d.Base); err != nil {
		return err
	}
	for _, r := range d.v.review.Reviews {
		d.start = cmp.Or(d.start, r.Base)
	}
	dir := d.e.Project.Dir
	n, subjects, err := workspace.Subjects(ctx, dir, d.tip, d.start)
	if err != nil {
		return err
	}
	if n > 0 {
		return errors.New(workspace.UnpushedText(d.Base, n, subjects))
	}
	if there, err := workspace.Contains(ctx, dir, d.tip, d.v.commit); err != nil || there {
		return cmp.Or(err, fmt.Errorf("%s on origin has the work already", d.Base))
	}
	return nil
}

// checkOutgoing looks at each commit by itself: what one of them adds and a later
// one removes would be published too.
func (d *delivery) checkOutgoing(ctx context.Context) error {
	dir, scan := d.e.Project.Dir, d.e.Store.Secrets
	if scan == nil {
		return errors.New("Mola can't look for credentials in the commits")
	}
	if err := workspace.CheckOutgoing(ctx, dir, d.tip, d.v.commit, scan); err != nil {
		return fmt.Errorf("Mola looked for credentials in the commits: %w", err)
	}
	if f := scan.First(d.title() + "\n" + d.body()); f != nil {
		return fmt.Errorf("the text of the pull request has %s", f.Kind)
	}
	names, err := workspace.Outgoing(ctx, dir, d.tip, d.v.commit)
	if err != nil {
		return err
	}
	for _, name := range names {
		low := strings.ToLower(name)
		if low == ".github/workflows" || low == ".github/actions" || strings.HasPrefix(low, ".github/workflows/") || strings.HasPrefix(low, ".github/actions/") {
			return fmt.Errorf("the commits change %s, and GitHub runs a workflow as soon as it is pushed. Read it, and then push it yourself: git push origin %s:refs/heads/%s", oneLine(name), d.v.commit, d.tree.Branch)
		}
	}
	return nil
}

// merge pushes a merge of the work into Base. If anything speaks against that but
// not against a pull request, the error is an onlyPR.
func (d *delivery) merge(ctx context.Context) error {
	dir := d.e.Project.Dir
	if d.gh != nil {
		if err := d.gh.mayMerge(ctx, d.Base); err != nil {
			return onlyPR{err}
		}
	}
	if d.now.Drivers != d.rs.origin.Drivers {
		return onlyPR{errors.New("the merge drivers in Git's config changed during the run")}
	}
	if err := workspace.CanMergeTree(ctx); err != nil {
		return err
	}
	tree, conflicts, err := d.net.MergeTree(ctx, d.tip, d.v.commit)
	if err != nil {
		return err
	}
	if len(conflicts) > 0 {
		return onlyPR{fmt.Errorf("it conflicts with %s on origin in %s", d.Base, oneLine(strings.Join(conflicts[:min(len(conflicts), maxListed)], ", ")))}
	}
	message := fmt.Sprintf("Merge %s\n\nMola run %s\n", d.title(), d.rs.ctx.RunID)
	commit, err := d.net.MergeCommit(ctx, tree, message, d.tip, d.v.commit)
	if err != nil {
		return err
	}
	checked, err := workspace.Tree(ctx, dir, d.v.commit)
	if err != nil {
		return err
	}
	if tree != checked { // others have pushed since the work began
		if err := d.checkMerged(ctx, commit); err != nil {
			return err
		}
	}
	switch d.e.allowed().Delivers() { // the checks can have taken a while
	case config.DeliverMerge:
	case config.DeliverPR:
		return onlyPR{errors.New("your settings no longer allow it")}
	default:
		return errNoLonger
	}
	var lost unsure
	if err := d.push(ctx, commit, d.Base); errors.As(err, &lost) || ctx.Err() != nil && err != nil {
		return err
	} else if err != nil {
		return onlyPR{fmt.Errorf("%s moved on origin, or origin refused the push (%w)", d.Base, err)}
	}
	d.As, d.Commit = config.DeliverMerge, commit
	return nil
}

var errNoLonger = errors.New("your settings no longer allow it")

// checkMerged runs the checks on a merge that is in no checkout yet.
func (d *delivery) checkMerged(ctx context.Context, commit string) error {
	rel, ok := d.tree.In(d.dir)
	if !ok {
		return errors.New("Mola can't find the directory of the checks in the merge")
	}
	root := filepath.Join(d.rs.ctx.RunDir, "worktrees", fmt.Sprintf("%03d-%s-merged", d.rs.ctx.Iteration, d.st.ID))
	w, err := workspace.Temporary(ctx, d.e.Project.Dir, root, commit, &d.rs.trust)
	if err != nil {
		return fmt.Errorf("make a fresh worktree of the merge: %w", err)
	}
	defer func() {
		if err := w.Discard(context.WithoutCancel(ctx)); err != nil {
			d.e.Log.Warn("remove the worktree of the merge", "path", root, "err", err)
		}
	}()
	fresh := &verdict{commit: commit}
	if err := d.e.runChecks(ctx, d.st, d.rs, filepath.Join(w.Root, rel), fresh); err != nil {
		return err
	}
	if len(fresh.reasons) > 0 {
		return fmt.Errorf("in a fresh worktree of the work merged with %s from origin, which has nothing that Git ignores: %s", d.Base, strings.Join(fresh.reasons, "; "))
	}
	return nil
}

// push is a push of which somebody looks whether it arrived.
func (d *delivery) push(ctx context.Context, commit, branch string) error {
	err := d.net.Push(ctx, commit, branch)
	if err == nil {
		return nil
	}
	look, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	there, lookErr := d.net.Has(look, commit, branch)
	switch {
	case lookErr != nil:
		return unsure{fmt.Errorf("%w, and Mola can't tell whether commit %.12s arrived (%w): look at %s on origin", err, commit, lookErr, branch)}
	case there:
		return nil
	}
	return err
}

func (d *delivery) pullRequest(ctx context.Context) error {
	if d.gh == nil {
		return errors.New("no pull request: origin is a directory, and only GitHub has them")
	}
	if d.e.allowed().Delivers() == config.Never {
		return errNoLonger
	}
	// origin can have changed while Mola tried to merge.
	if err := d.fetch(ctx); err != nil {
		return err
	}
	file := filepath.Join(d.rs.ctx.RunDir, fmt.Sprintf("%03d-%s-pull-request.md", d.rs.ctx.Iteration, d.st.ID))
	if err := writeArtifact(file, d.body()); err != nil {
		return err
	}
	if err := d.push(ctx, d.v.commit, d.tree.Branch); err != nil {
		return err
	}
	d.Branch = d.tree.Branch
	address, err := d.gh.open(ctx, d.tree.Branch, d.Base, d.title(), file)
	if err != nil {
		return fmt.Errorf("branch %s is on origin, but there is no pull request (%w)", d.tree.Branch, err)
	}
	d.As, d.URL = config.DeliverPR, address
	return nil
}

// title is for people who may not see the ticket.
func (d *delivery) title() string {
	id := d.e.ticketOf(d.rs)
	title, _ := d.rs.ctx.Event["title"].(string)
	if title = strings.TrimSpace(oneLine(title)); id == "" || title == "" {
		title = "Work of flow " + d.rs.flow.Name
		if id == "" {
			id = d.rs.ctx.RunID
		}
	}
	if r := []rune(title); len(r) > 200 { // GitHub takes 256 characters
		title = string(r[:200]) + "…"
	}
	return fmt.Sprintf("%s (%s)", title, id)
}

func (d *delivery) body() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Made by Mola run `%s`, from commit %s.\n\nThese checks passed:\n\n", d.rs.ctx.RunID, d.v.commit)
	for _, c := range d.v.checks {
		fmt.Fprintf(&b, "- `%s`\n", strings.ReplaceAll(oneLine(c.Name), "`", "'"))
	}
	if low := d.v.review.Low; len(low) == 0 {
		b.WriteString("\nThe review found nothing.\n")
	} else {
		// In a block of code, so that a name with @ in it notifies nobody.
		b.WriteString("\nThe review found only this, all of it of low severity:\n\n~~~text\n")
		for _, f := range low {
			b.WriteString(strings.ReplaceAll(oneLine(fmt.Sprintf("- %s (%s)", f.Title, f.Location())), "~~~", "---") + "\n")
		}
		b.WriteString("~~~\n")
	}
	if d.e.ticketOf(d.rs) != "" {
		b.WriteString("\nThe text of the ticket isn't here on purpose, since it can be private.\n")
	}
	return b.String()
}

// oneLine puts text on one line, without what a terminal or GitHub would act on.
func oneLine(text string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if printable.Unsafe(r) {
			return ' '
		}
		return r
	}, text)), " ")
}

// String says what became of the work, in one line.
func (d *Delivery) String() string {
	switch {
	case d.As == config.DeliverMerge:
		return fmt.Sprintf("merged into %s on origin as %.12s", d.Base, d.Commit)
	case d.As == config.DeliverPR && d.Reason != "":
		return "opened a pull request: " + d.URL + " (" + d.Reason + ")"
	case d.As == config.DeliverPR:
		return "opened a pull request: " + d.URL
	}
	return "Mola merged nothing and opened no pull request: " + d.Reason
}
