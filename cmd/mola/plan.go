package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/mlloyd5/mola/internal/plan"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

const planUsage = `usage: mola plan <command> [args] [flags]

A plan is a file, plans/<name>.md. Its tasks become tickets.
  new <name> [title] [-from file]
                    write a template, or a copy of a file that passes check
  check <name|file> list what is wrong, by line
  apply <name> [-dry-run] [-yes]
                    show what changes in the tickets, ask, and change it
  status [name]     every plan, or the tasks of one and what to do next
  start <name> [task...] [-all] [-dry-run] [-yes]
                    approve the tasks that can start, or those named, and run
                    them in the background, one worker for each flow. -all also
                    approves the ones that wait, so that mola serve runs them
                    once nothing blocks them

apply and start are for the operator; a run may use the others.
`

func planHelp(args []string, w io.Writer) (bool, error) {
	if len(args) == 0 {
		return true, errors.New(planUsage)
	}
	if args[0] == "help" || asksHelp(args) {
		_, err := io.WriteString(w, planUsage)
		return true, err
	}
	return false, nil
}

func cmdPlan(ctx context.Context, o operator, args []string) error {
	run := map[string]func(context.Context, []string) error{
		"new": o.planNew, "check": o.planCheck, "apply": o.planApply, "status": o.planStatus, "start": o.planStart,
	}[args[0]]
	if run == nil {
		return fmt.Errorf("unknown command %q (try mola plan help)", args[0])
	}
	return run(ctx, args[1:])
}

// named finds the plan that arg names: a bare word, or the path of a file in
// the project's plans, as a shell completes it. Any other path isn't a plan of
// the project, even if one has its name: the wrong file must not pass a check.
func (o operator) named(arg string) (name string, ok bool) {
	if plan.ValidName(arg) == nil {
		return arg, true
	}
	name, ok = strings.CutSuffix(filepath.Base(arg), ".md")
	return name, ok && plan.ValidName(name) == nil && sameDir(filepath.Dir(arg), filepath.Join(o.p.Dir, plan.Dir))
}

// planPath is where plan name is, in full unless that is relative to the
// current directory: a run in a worktree reaches the main project's plans.
func (o operator) planPath(name string) string {
	if sameDir(".", o.p.Dir) {
		return plan.Rel(name)
	}
	return filepath.Join(o.p.Dir, plan.Dir, name+".md")
}

// onePlan parses args that must name exactly one plan.
func (o operator) onePlan(fs *flag.FlagSet, args []string, usage string) (string, error) {
	pos, err := parseArgs(fs, args)
	if err != nil {
		return "", err
	}
	if len(pos) != 1 {
		return "", errors.New("usage: mola plan " + usage)
	}
	return o.planName(pos[0])
}

func (o operator) planName(arg string) (string, error) {
	name, ok := o.named(arg)
	if !ok {
		return "", fmt.Errorf("%s isn't one of this project's plans; pass a plan's name, such as csv-export, or make a plan from a file with mola plan new <name> -from <file>", displayName(arg))
	}
	return name, nil
}

func (o operator) planNew(_ context.Context, args []string) error {
	fs := newFlags("plan new")
	from := fs.String("from", "", "copy this file instead of the template")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || len(pos) > 2 || *from != "" && len(pos) > 1 {
		return errors.New("usage: mola plan new <name> [title | -from file]")
	}
	name := strings.TrimSuffix(strings.TrimPrefix(filepath.ToSlash(pos[0]), plan.Dir+"/"), ".md")
	if err := plan.ValidName(name); err != nil {
		return err
	}
	title := capitalize(strings.ReplaceAll(name, "-", " "))
	if len(pos) == 2 {
		title = pos[1]
	}
	text, err := plan.Template(title)
	if err != nil {
		return err
	}
	if *from != "" {
		if text, err = o.draft(*from); err != nil {
			return err
		}
	}
	path := filepath.Join(o.p.Dir, plan.Dir, name+".md")
	if err := writeNew(path, text); errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%s exists already; edit it, or choose another name", displayName(o.planPath(name)))
	} else if err != nil {
		return err
	}
	if *from != "" {
		o.printf("wrote %s; read it, then: mola plan apply %s\n", displayName(o.planPath(name)), name)
		return nil
	}
	o.printf("wrote %s; fill it in, then: mola plan check %s\n", displayName(o.planPath(name)), name)
	return nil
}

// draft returns the text of a file that is a valid plan. Its problems are
// printed, so that whoever wrote it can fix them.
func (o operator) draft(path string) (string, error) {
	pl, ps, err := plan.LoadFile(o.p, path)
	if err != nil {
		return "", err
	}
	o.problems(path, ps)
	if plan.Failed(ps) {
		return "", fmt.Errorf("%s isn't a valid plan yet; nothing was written", displayName(path))
	}
	return pl.Text, nil
}

// writeNew creates path, and leaves nothing behind if it can't be written.
func writeNew(path, text string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(path)
	}
	return err
}

// problems prints ps the way compilers do, which editors turn into links.
func (o operator) problems(path string, ps []plan.Problem) {
	for _, p := range ps {
		o.printf("%s\n", problemLine(path, p))
	}
}

func problemLine(path string, p plan.Problem) string {
	at := displayName(path)
	if p.Line > 0 {
		at += fmt.Sprintf(":%d", p.Line)
	}
	kind := "error"
	if p.Warning {
		kind = "warning"
	}
	return at + ": " + kind + ": " + p.Text
}

// badPlan is the error for a plan whose problems were printed.
func badPlan(path string, ps []plan.Problem) error {
	n := 0
	for _, p := range ps {
		if !p.Warning {
			n++
		}
	}
	return fmt.Errorf("%s in %s", plural(n, "error"), displayName(path))
}

func (o operator) planCheck(_ context.Context, args []string) error {
	fs := newFlags("plan check")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: mola plan check <name|file>")
	}
	path := pos[0]
	load := func() (*plan.Plan, []plan.Problem, error) { return plan.LoadFile(o.p, path) }
	next := "mola plan new <name> -from " + path
	name, ours := o.named(path)
	if ours {
		path, next = o.planPath(name), "mola plan apply "+name
		load = func() (*plan.Plan, []plan.Problem, error) { return plan.Load(o.p, name) }
	}
	pl, ps, err := load()
	if !ours && errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("there is no file %s here; mola plan check takes the path of a file, or a plan's name without .md", displayName(path))
	}
	if err != nil {
		return err
	}
	o.problems(path, ps)
	if plan.Failed(ps) {
		return badPlan(path, ps)
	}
	first := 0
	for _, t := range pl.Tasks {
		if len(t.After) == 0 {
			first++
		}
	}
	o.printf("ok: %s, %d with nothing to wait for\nnext: %s\n", plural(len(pl.Tasks), "task"), first, displayName(next))
	return nil
}

func (o operator) planApply(ctx context.Context, args []string) error {
	fs := newFlags("plan apply")
	dry := fs.Bool("dry-run", false, "show the difference, and change nothing")
	yes := fs.Bool("yes", false, "don't ask")
	name, err := o.onePlan(fs, args, "apply <name> [-dry-run] [-yes]")
	if err != nil {
		return err
	}
	if err := operatorOnly("plan apply"); err != nil {
		return err
	}
	c, ps, err := plan.Diff(ctx, o.p, o.options(), o.worked, name)
	if err != nil {
		return err
	}
	o.problems(o.planPath(name), ps)
	if c == nil {
		return badPlan(o.planPath(name), ps)
	}
	for _, l := range c.Lines() {
		o.printf("%s\n", l)
	}
	if c.Empty() {
		o.printf("no ticket has to change\n")
	}
	alone := ""
	if n := c.Approves(); n > 0 {
		alone = fmt.Sprintf("your settings approve %d of the plan's tickets by themselves, and mola serve starts them\n", n)
	}
	o.printf("%s", alone)
	if *dry {
		o.printf("dry run: nothing changed\n")
		return nil
	}
	if !c.Empty() {
		if err := o.confirm(ctx, *yes, "\n"+applyQuestion(c), "applying the plan", "changed"); err != nil {
			return err
		}
	}
	epic, err := c.Apply(ctx)
	if err != nil {
		return err
	}
	if c.Empty() {
		return nil
	}
	created, changed := c.Counts()
	o.printf("applied to epic %s: %d created, %d changed\n%snext: mola plan start %s\n", epic, created, changed, alone, name)
	return nil
}

// applyQuestion asks about the tickets that c creates and changes.
func applyQuestion(c *plan.Change) string {
	var parts []string
	created, changed := c.Counts()
	if created > 0 {
		parts = append(parts, "create "+countTickets(created))
	}
	if changed > 0 {
		parts = append(parts, "change "+countTickets(changed))
	}
	return capitalize(strings.Join(parts, " and ")) + "?"
}

// planned is a plan's file and its tickets, read together.
type planned struct {
	name     string
	file     *plan.Plan // nil if there is none, or it can't be read as one
	problems []plan.Problem
	invalid  bool // the file is there and doesn't pass check
	tickets  plan.Tickets
	keys     map[string]string // ticket ID to task key
	blocked  map[string]string // task key to what it waits for
	checks   map[string]string // task key to its check and how that ended
	work     map[string]routeRow
	runs     map[string][]store.Run // by ticket, also closed ones; only read for the dashboard
	err      error                  // why the rest could not be read
}

// loader reads and checks the file of a plan, as plan.Load does.
type loader func(name string) (*plan.Plan, []plan.Problem, error)

func (o operator) load(name string) (*plan.Plan, []plan.Problem, error) {
	return plan.Load(o.p, name)
}

// readPlan reads plan name without writing anything.
func (o operator) readPlan(ctx context.Context, name string) (*planned, error) {
	if err := plan.ValidName(name); err != nil {
		return nil, err
	}
	s, err := ticketdb.OpenExisting(ticketdb.Path(o.p), o.options())
	if errors.Is(err, os.ErrNotExist) {
		s, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	if s != nil {
		defer s.Close()
	}
	pd := readPlan(ctx, s, o.load, name)
	if pd.err != nil || pd.tickets.Epic == nil {
		return pd, pd.err
	}
	pd.work, err = o.work(ctx)
	return pd, err
}

// readPlan reads all of plan name but where its tickets stand. s is nil for a
// project with no tickets.
func readPlan(ctx context.Context, s *ticketdb.Store, load loader, name string) *planned {
	pd := &planned{name: name, keys: map[string]string{}, blocked: map[string]string{}, checks: map[string]string{}}
	var ferr error
	pd.file, pd.problems, ferr = load(name)
	pd.invalid = plan.Failed(pd.problems)
	if pd.tickets, pd.err = plan.Applied(ctx, s, name); pd.err != nil {
		return pd
	}
	if pd.tickets.Epic == nil {
		pd.err = ferr
		return pd
	}
	for key, m := range pd.tickets.Tasks {
		pd.keys[m.ID] = key
	}
	if pd.tickets.Epic.Status == ticketdb.StatusClosed {
		return pd // nothing waits any more
	}
	for key, m := range pd.tickets.Tasks {
		if pd.blocked[key], pd.err = blockers(ctx, s, m.Ticket, pd.keys); pd.err != nil {
			return pd
		}
	}
	return pd
}

// planNames lists the plans that have a file or an epic. s may be nil.
func (o operator) planNames(ctx context.Context, s *ticketdb.Store) ([]string, error) {
	names, err := plan.Names(o.p)
	if err != nil || s == nil {
		return names, err
	}
	ts, err := s.List(ctx, ticketdb.StatusOpen, ticketdb.StatusInProgress, ticketdb.StatusDeferred, ticketdb.StatusClosed)
	for _, t := range ts {
		name := t.Common().Label(ticket.PlanLabel)
		if t.Type == ticket.TypeEpic && t.CreatedBy == ticketdb.Operator.String() && plan.ValidName(name) == nil && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names, err
}

// readPlans reads every plan but where its tickets stand. One that can't be
// read says so itself and doesn't hide the others.
func (o operator) readPlans(ctx context.Context, load loader) ([]*planned, error) {
	s, err := ticketdb.OpenExisting(ticketdb.Path(o.p), o.options())
	if errors.Is(err, os.ErrNotExist) {
		s, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	if s != nil {
		defer s.Close()
	}
	names, err := o.planNames(ctx, s)
	if err != nil {
		return nil, err
	}
	var out []*planned
	for _, name := range names {
		out = append(out, readPlan(ctx, s, load, name))
	}
	return out, nil
}

// changed says how the file differs from what was applied, or "".
func (pd *planned) changed() string {
	path := plan.Rel(pd.name)
	switch {
	case pd.invalid:
		return path + " has errors: mola plan check " + pd.name
	case pd.file == nil:
		return path + " is gone; its tickets stay"
	case pd.tickets.Epic == nil:
		return path + " has not been applied: mola plan apply " + pd.name
	case pd.file.Hash != pd.tickets.Hash:
		return path + " changed since it was applied: mola plan apply " + pd.name + " shows how"
	}
	return ""
}

// closed reports whether the operator closed the plan, by closing its epic.
func (pd *planned) closed() bool {
	return pd.tickets.Epic != nil && pd.tickets.Epic.Status == ticketdb.StatusClosed
}

// order lists the keys of the plan's tickets as in the file, then the others.
func (pd *planned) order() (keys []string) {
	if pd.file != nil {
		for _, t := range pd.file.Tasks {
			if _, ok := pd.tickets.Tasks[t.Key]; ok && !slices.Contains(keys, t.Key) {
				keys = append(keys, t.Key)
			}
		}
	}
	for _, k := range pd.tickets.Order {
		if !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	return keys
}

// state is one word for where a task stands. A ticket that can start is
// "ready", and "approved" once a serving Mola would take it. One whose run lost
// its worker is "interrupted".
func (pd *planned) state(key string) string {
	m := pd.tickets.Tasks[key]
	r, open := pd.work[m.ID]
	if m.Status == ticketdb.StatusClosed || !open {
		return "closed"
	}
	switch s := r.state(); s {
	case workUnapproved:
		return "ready"
	case workRouted:
		return "approved"
	case workWaiting:
		if pd.blocked[key] != "" {
			return "blocked"
		}
		return s
	default:
		return s
	}
}

func (o operator) planStatus(ctx context.Context, args []string) error {
	if err := ticketdb.CheckMoved(o.p); err != nil {
		return err
	}
	if len(args) == 0 {
		return o.planList(ctx)
	}
	name, err := o.onePlan(newFlags("plan status"), args, "status [name]")
	if err != nil {
		return err
	}
	pd, err := o.readPlan(ctx, name)
	if err != nil {
		return err
	}
	if pd.tickets.Epic == nil {
		o.printf("%s\n", pd.changed())
		return nil
	}
	closed := ""
	if pd.closed() {
		closed = ", closed"
	}
	o.printf("%s  %s  (epic %s%s)\n", name, displayName(o.p.Secrets().Redact(pd.tickets.Epic.Title)), pd.tickets.Epic.ID, closed)
	if c := pd.changed(); c != "" {
		o.printf("%s\n", c)
	}
	st, err := openExisting(o.p)
	if err != nil {
		return err
	}
	if st != nil {
		defer st.Close()
	}
	var runs map[string][]store.Run
	if st != nil {
		if runs, err = planRuns(ctx, st, []*planned{pd}); err != nil {
			return err
		}
	}
	tw := tabwriter.NewWriter(o.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "\nTASK\tTICKET\tSTATE\tROUTE\tBLOCKED BY\tCHECK\tTITLE")
	for _, key := range pd.order() {
		m := pd.tickets.Tasks[key]
		check, err := checkResult(ctx, st, m.Labels, runs[m.ID], pd.work[m.ID])
		if err != nil {
			return err
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", displayName(key), m.ID, pd.state(key), cmp.Or(pd.work[m.ID].flow(), "-"),
			cmp.Or(displayName(pd.blocked[key]), "-"), cmp.Or(displayName(check), "-"), displayName(truncate(o.p.Secrets().Redact(m.Title), 60)))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	o.nextSteps(pd)
	return nil
}

// checkResult is a ticket's check and how it ended in the last of the ticket's
// runs that ran it. A later run, such as a review, may not. r is the ticket's
// row while it is open: runs lacks one whose saved event was redacted.
func checkResult(ctx context.Context, st *store.Store, labels []string, runs []store.Run, r routeRow) (string, error) {
	check := ""
	for _, l := range labels {
		if name, ok := strings.CutPrefix(l, ticket.CheckLabel); ok {
			check = name
		}
	}
	if check == "" || st == nil {
		return check, nil
	}
	var ids []string
	for _, run := range runs {
		ids = append(ids, run.ID)
	}
	if r.Delivery != nil {
		ids = append(ids, r.Delivery.RunID)
	}
	if r.run != nil {
		ids = append(ids, r.run.ID)
	}
	for _, id := range slices.Backward(ids) {
		hooks, err := st.HookResults(ctx, id)
		if err != nil {
			return "", err
		}
		for _, h := range slices.Backward(hooks) {
			if h.Check == check {
				return check + " " + h.Status, nil
			}
		}
	}
	return check, nil
}

// nextSteps says what the operator can do about each task that needs them.
func (o operator) nextSteps(pd *planned) {
	o.printf("\n")
	ready, open := 0, 0
	for _, key := range pd.order() {
		r, ok := pd.work[pd.tickets.Tasks[key].ID]
		if !ok {
			continue
		}
		open++
		if r.startable() {
			ready++
			if r.stuck != "" && r.state() != workUnapproved {
				o.printf("%s: %s\n", displayName(key), displayName(r.stuck))
			}
			continue
		}
		if r.state() != workWaiting {
			o.printf("%s: %s\n", displayName(key), o.held(r, ""))
		}
	}
	switch epic := pd.tickets.Epic; {
	case ready > 0:
		o.printf("%d can start: mola plan start %s\n", ready, pd.name)
	case open == 0 && epic.Status != ticketdb.StatusClosed:
		o.printf("every task is closed; to finish the plan: mola ticket close %s\n", epic.ID)
	}
}

// planList shows every plan that has a file or an epic.
func (o operator) planList(ctx context.Context) error {
	plans, err := o.readPlans(ctx, o.load)
	if err != nil {
		return err
	}
	if len(plans) == 0 {
		o.printf("no plans yet; mola plan new <name> writes one\n")
		return nil
	}
	work := map[string]routeRow{}
	if slices.ContainsFunc(plans, func(pd *planned) bool { return pd.tickets.Epic != nil }) {
		if work, err = o.work(ctx); err != nil {
			return err
		}
	}
	tw := tabwriter.NewWriter(o.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "PLAN\tCLOSED\tNOTE")
	for _, pd := range plans {
		if pd.err != nil {
			fmt.Fprintf(tw, "%s\t-\t%s\n", pd.name, displayName(o.p.Secrets().Redact(pd.err.Error())))
			continue
		}
		pd.work = work
		done := "-"
		if pd.tickets.Epic != nil {
			n := 0
			for key := range pd.tickets.Tasks {
				if pd.state(key) == "closed" {
					n++
				}
			}
			done = fmt.Sprintf("%d of %d", n, len(pd.tickets.Tasks))
		}
		note := pd.changed()
		if pd.closed() {
			note = strings.TrimSuffix("closed; "+note, "; ")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", pd.name, done, cmp.Or(note, "-"))
	}
	return tw.Flush()
}

func (o operator) planStart(ctx context.Context, args []string) error {
	fs := newFlags("plan start")
	all := fs.Bool("all", false, "approve the tasks that wait too")
	dry := fs.Bool("dry-run", false, "show what would run, and start nothing")
	yes := fs.Bool("yes", false, "don't ask")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 || *all && len(pos) > 1 {
		return errors.New("usage: mola plan start <name> [task... | -all] [-dry-run] [-yes]")
	}
	if err := operatorOnly("plan start"); err != nil {
		return err
	}
	if err := ticketdb.CheckMoved(o.p); err != nil {
		return err
	}
	name, err := o.planName(pos[0])
	if err != nil {
		return err
	}
	keys := pos[1:]
	pd, err := o.readPlan(ctx, name)
	if err != nil {
		return err
	}
	if pd.tickets.Epic == nil {
		return errors.New(pd.changed())
	}
	if c := pd.changed(); c != "" {
		o.printf("warning: %s; this starts the tickets as they were applied\n\n", c)
	}
	for _, k := range keys {
		if _, ok := pd.tickets.Tasks[k]; !ok {
			return fmt.Errorf("plan %s has no ticket for a task %q (it has %s)", name, k, strings.Join(pd.order(), ", "))
		}
	}
	now, later := o.pick(pd, keys, *all)
	if len(now)+len(later) == 0 {
		return fmt.Errorf("nothing to start in plan %s; mola plan status %s says what comes next", name, name)
	}
	if err := o.launchShown(ctx, now, later, *dry, *yes); err != nil || *dry {
		return err
	}
	o.printf("next: mola plan status %s\n", name)
	return nil
}

// pick prints how each chosen task stands, all of them for no keys, and
// returns the tickets to start now and, with all, those to approve for later.
func (o operator) pick(pd *planned, keys []string, all bool) (now, later []routeRow) {
	tw := tabwriter.NewWriter(o.out, 0, 2, 2, ' ', 0)
	for _, key := range pd.order() {
		r, open := pd.work[pd.tickets.Tasks[key].ID]
		chosen := slices.Contains(keys, key)
		if len(keys) > 0 && !chosen || !open && !chosen {
			continue
		}
		what := "closed"
		switch {
		case !open:
		case r.startable():
			what, now = "→ "+r.Decision.Flow, append(now, r)
		default:
			what = o.held(r, pd.blocked[key])
			if all && r.state() == workWaiting && r.approvable(o.p) {
				what, later = "→ "+r.Decision.Flow+" later, "+what, append(later, r)
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", displayName(key), pd.tickets.Tasks[key].ID, displayName(truncate(o.p.Secrets().Redact(pd.tickets.Tasks[key].Title), 50)), what)
	}
	tw.Flush()
	return now, later
}
