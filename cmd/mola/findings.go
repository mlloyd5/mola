package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/proc"
	"github.com/mlloyd5/mola/internal/secret"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/workspace"
)

const findingUsage = `usage: mola finding <command> <id> [flags]

A finding is a problem that a reviewer reported in a step with output: review.
mola findings lists them. Nothing in Mola acts on one: these commands only
record what became of it.

  show <id> [-json]       everything recorded about it
  reproduce <id> -run "<command>" [-timeout 10m]
                          run a command with sh -c where the reviewer worked,
                          and save its exit code and the end of its output.
                          Let it exit 1 if the problem is there and 0 if not.
                          Exit code: 0 reproduced, 1 not, 2 the command broke
                          or Mola could not run it or save the result
  confirm <id> [-reason TEXT]   it is a real problem (operator only)
  dismiss <id> [-reason TEXT]   it isn't, or doesn't matter (operator only)
`

func findingHelp(args []string, w io.Writer) (bool, error) {
	if len(args) == 0 {
		return true, errors.New(findingUsage)
	}
	if args[0] == "help" || args[0] == "-h" {
		_, err := io.WriteString(w, findingUsage)
		return true, err
	}
	return false, nil
}

// noHelp is for a command whose flags say it all, but that has to find the
// project like the ones with a help text.
func noHelp([]string, io.Writer) (bool, error) { return false, nil }

// findings is the store that the commands read, for a person or for a run.
type findings struct {
	p           *config.Project
	st          *store.Store
	run         string // MOLA_RUN_ID, or "" for the operator
	ownOnly     bool   // memory is off, so the run sees nothing of earlier ones
	out, errOut io.Writer
}

// openFindings doesn't create mola.db. Without one, st is nil.
func openFindings(p *config.Project, scan *secret.Scanner, out, errOut io.Writer) (*findings, error) {
	st, err := openExisting(p)
	if err != nil {
		return nil, err
	}
	if st != nil {
		st.Secrets = scan
	}
	run := os.Getenv("MOLA_RUN_ID")
	return &findings{p: p, st: st, run: run, ownOnly: run != "" && os.Getenv("MOLA_MEMORY") == "off", out: out, errOut: errOut}, nil
}

func (c *findings) close() {
	if c.st != nil {
		c.st.Close()
	}
}

func cmdFindings(ctx context.Context, p *config.Project, scan *secret.Scanner, args []string, out, errOut io.Writer) error {
	fs := newFlags("findings")
	run := fs.String("run", "", "only of this run (id prefix ok)")
	status := fs.String("status", "", "only with this status: "+strings.Join(store.FindingStatuses, ", "))
	limit := fs.Int("n", 50, "how many")
	asJSON := fs.Bool("json", false, "JSON output")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 || *limit < 1 {
		return errors.New("usage: mola findings [-run ID] [-status S] [-n N] [-json]")
	}
	if *status != "" {
		if err := known("status", []string{*status}, store.FindingStatuses); err != nil {
			return err
		}
	}
	c, err := openFindings(p, scan, out, errOut)
	if err != nil {
		return err
	}
	defer c.close()
	return c.list(ctx, *run, *status, *limit, *asJSON)
}

func (c *findings) list(ctx context.Context, run, status string, limit int, asJSON bool) error {
	list, reports, incomplete := []store.Finding{}, []store.Report{}, []store.Report{}
	if c.ownOnly {
		run = cmp.Or(run, c.run)
	}
	if c.st == nil && run != "" {
		return fmt.Errorf("run %q not found", run)
	}
	if c.st != nil {
		if run != "" {
			r, err := c.st.LookupRun(ctx, run)
			if err != nil {
				return err
			}
			if r.Profile.Holdout && c.run != "" && r.ID != c.run {
				return fmt.Errorf("run %q not found", run) // as if it weren't there, like its findings
			}
			if run = r.ID; c.ownOnly && run != c.run {
				return errors.New("memory is off for this agent or flow (MOLA_MEMORY=off), so it can only list its own run's findings")
			}
			if reports, err = c.st.Reports(ctx, run, c.run); err != nil {
				return err
			}
			incomplete = slices.DeleteFunc(slices.Clone(reports), func(r store.Report) bool { return r.Complete })
		}
		var err error
		// One more, to know whether there are any.
		if list, err = c.st.Findings(ctx, store.FindingFilter{Run: run, Status: status, Reader: c.run, Limit: limit + 1}); err != nil {
			return err
		}
	}
	since := "" // the list goes back to the first review
	if len(list) > limit {
		list = list[:limit]
		since = list[limit-1].At
		fmt.Fprintf(c.errOut, "only the first %d; use -n for more\n", limit)
	}
	if c.st != nil && run == "" {
		var err error
		if incomplete, err = c.st.IncompleteReports(ctx, since, c.run, maxIncomplete+1); err != nil {
			return err
		}
	}
	// Few findings can also mean that a reviewer failed.
	defer c.warnIncomplete(incomplete, run == "")
	if asJSON {
		return writeJSON(c.out, list)
	}
	switch {
	case len(list) > 0:
		return printFindings(c.out, list)
	case run != "" && len(reports) == 0:
		fmt.Fprintln(c.out, "no reviews in this run")
	case len(incomplete) > 0:
		fmt.Fprintln(c.out, "no findings, but not every review is complete, so there may be problems that nobody reported")
	default:
		fmt.Fprintln(c.out, "no findings")
	}
	return nil
}

// maxIncomplete is how many incomplete reviews the list of all runs names.
const maxIncomplete = 5

// warnIncomplete names reviews that say nothing about the code. For all runs
// there can be one more than it shows.
func (c *findings) warnIncomplete(reports []store.Report, allRuns bool) {
	for i, r := range reports {
		where := "step " + r.Step
		if allRuns {
			if i == maxIncomplete {
				fmt.Fprintf(c.errOut, "older incomplete reviews aren't shown; see one run's with -run\n")
				return
			}
			where += " of run " + r.RunID
		}
		fmt.Fprintln(c.errOut, displayName(fmt.Sprintf("incomplete review: %s, %s%s: %s", where, branchName(r.Branch), r.Agent, truncate(oneLine(r.Detail), 300))))
	}
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func printFindings(out io.Writer, list []store.Finding) error {
	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tSEVERITY\tSTATUS\tGROUP\tREVIEWER\tWHERE\tTITLE\tRUN")
	for _, f := range list {
		fmt.Fprintf(w, "%d\t%s\t%s\t%d\t%s\t%s\t%s\t%s\n", f.ID, f.Severity, f.Status, f.Group,
			displayName(branchName(f.Branch)+f.Agent), displayName(truncate(f.Location(), 60)), displayName(truncate(f.Title, 70)), f.RunID)
	}
	return w.Flush()
}

func cmdFinding(ctx context.Context, p *config.Project, scan *secret.Scanner, args []string, out, errOut io.Writer) error {
	name, args := args[0], args[1:]
	run := map[string]func(*findings, context.Context, []string) error{
		"show": (*findings).show, "reproduce": (*findings).reproduce,
		"confirm": func(c *findings, ctx context.Context, args []string) error {
			return c.decide(ctx, "confirm", store.FindingConfirmed, args)
		},
		"dismiss": func(c *findings, ctx context.Context, args []string) error {
			return c.decide(ctx, "dismiss", store.FindingDismissed, args)
		},
	}[name]
	if run == nil {
		return fmt.Errorf("unknown command %q (try mola finding help)", name)
	}
	c, err := openFindings(p, scan, out, errOut)
	if err != nil {
		return err
	}
	defer c.close()
	return run(c, ctx, args)
}

// one returns the finding that args name. A holdout run's isn't there for
// another run, like everything else about it.
func (c *findings) one(ctx context.Context, args []string, usage string) (store.Finding, error) {
	if len(args) != 1 {
		return store.Finding{}, errors.New("usage: mola finding " + usage)
	}
	id, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil {
		return store.Finding{}, fmt.Errorf("%q is not the number of a finding; mola findings lists them", args[0])
	}
	if c.st == nil {
		return store.Finding{}, fmt.Errorf("there is no finding %d", id)
	}
	f, err := c.st.Finding(ctx, id, c.run)
	if err == nil && c.ownOnly && f.RunID != c.run {
		err = fmt.Errorf("there is no finding %d in this run, and memory is off for this agent or flow (MOLA_MEMORY=off)", id)
	}
	return f, err
}

func (c *findings) show(ctx context.Context, args []string) error {
	const usage = "show <id> [-json]"
	fs := newFlags("finding show")
	asJSON := fs.Bool("json", false, "JSON output")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	f, err := c.one(ctx, pos, usage)
	if err != nil {
		return err
	}
	runs, err := c.st.Reproductions(ctx, f.ID)
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(c.out, struct {
			store.Finding
			Reproductions []store.Reproduction `json:"reproductions"`
		}{f, runs})
	}
	same, err := c.group(ctx, f)
	if err != nil {
		return err
	}
	line := func(name, value string) {
		if value != "" {
			fmt.Fprintf(c.out, "%-9s %s\n", name, displayName(value))
		}
	}
	line("finding", fmt.Sprintf("%d · %s", f.ID, f.Severity))
	line("title", f.Title)
	line("status", f.Status)
	line("reason", oneLine(f.Reason))
	line("where", f.Location())
	line("commit", commitText(f.Head, f.Dirty))
	line("reviewer", fmt.Sprintf("%s%s, step %s of run %s, %s", branchName(f.Branch), f.Agent, f.Step, f.RunID, localTime(f.At)))
	line("same code", strings.Join(same, ", "))
	fmt.Fprintln(c.out, "\nWritten by a model. Check it before you act on it.")
	for _, part := range []struct{ name, text string }{{"what", f.Body}, {"fix", f.Recommendation}} {
		if text := strings.TrimSpace(part.text); text != "" {
			fmt.Fprintf(c.out, "\n%s\n%s\n", part.name, indent(displayText(text)))
		}
	}
	for _, r := range runs {
		by := "the operator"
		if r.ByRun != "" {
			by = "run " + r.ByRun
		}
		fmt.Fprintf(c.out, "\n%s by %s, %s\n", displayName(verdict(r.Exit)), displayName(by), localTime(r.At))
		// With its line breaks: joined, a comment would swallow what follows,
		// and this wouldn't be the command that ran.
		fmt.Fprintf(c.out, "command\n%s\n", indent(displayText(r.Command)))
		line("commit", commitText(r.Head, r.Dirty))
		if r.Output != "" {
			fmt.Fprintf(c.out, "output\n%s\n", indent(displayText(r.Output)))
		}
	}
	return nil
}

// group lists the other findings about the same lines.
func (c *findings) group(ctx context.Context, f store.Finding) ([]string, error) {
	all, err := c.st.Findings(ctx, store.FindingFilter{Run: f.RunID, Reader: c.run})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, o := range all {
		if o.Group == f.Group && o.ID != f.ID && o.Seq == f.Seq {
			out = append(out, fmt.Sprintf("%d (%s%s, %s)", o.ID, branchName(o.Branch), o.Agent, o.Status))
		}
	}
	slices.Sort(out)
	return out, nil
}

func commitText(head string, dirty bool) string {
	switch {
	case head == "":
		return ""
	case dirty:
		return short(head) + " with uncommitted changes"
	}
	return short(head)
}

func short(head string) string { return fmt.Sprintf("%.12s", head) }

func verdict(exit int) string {
	switch exit {
	case 0:
		return "not reproduced (exit 0)"
	case 1:
		return "reproduced (exit 1)"
	case -1:
		return "broke (did not exit by itself)"
	}
	return fmt.Sprintf("broke (exit %d)", exit)
}

// exitWith is an error with an exit code of its own.
type exitWith struct {
	error
	code int
}

func (e exitWith) ExitCode() int { return e.code }

// reproduceErr gives an error of mola finding reproduce an exit code. 1 says
// that the problem isn't there, so nothing but a command that ran and exited
// with 0 may end with it, not even a mola.yaml that doesn't load.
func reproduceErr(err error) error {
	var own exitWith
	if err == nil || errors.As(err, &own) {
		return err
	}
	return exitWith{err, 2}
}

// reproduce runs a command and saves how it ended. A run may do this too: the
// evidence is the command and its output, which anyone can repeat.
func (c *findings) reproduce(ctx context.Context, args []string) error {
	const usage = `reproduce <id> -run "<command>" [-timeout 10m]`
	fs := newFlags("finding reproduce")
	command := fs.String("run", "", "shell command that exits 1 if the problem is there")
	timeout := fs.Duration("timeout", 10*time.Minute, "stop it after this long")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*command) == "" || *timeout <= 0 {
		return errors.New("usage: mola finding " + usage)
	}
	f, err := c.one(ctx, pos, usage)
	if err != nil {
		return err
	}
	r := store.Reproduction{FindingID: f.ID, Command: *command, Workdir: f.Workdir, ByRun: c.run}
	if info, err := os.Stat(r.Workdir); err != nil || !info.IsDir() { // a worktree that was cleaned up
		r.Workdir = c.p.Dir
	}
	if r.Head, r.Dirty, err = workspace.Revision(ctx, r.Workdir, c.p.Settings.StateDir); err != nil {
		return err
	}
	if r.Head != f.Head {
		fmt.Fprintf(c.errOut, "note: the finding is about commit %s, and %s is at %s\n", cmp.Or(short(f.Head), "none"), displayName(r.Workdir), cmp.Or(short(r.Head), "none"))
	}
	res, runErr := proc.Run(ctx, proc.Cmd{Name: "sh", Args: []string{"-c", *command}, Dir: r.Workdir, Timeout: *timeout})
	if ctx.Err() != nil {
		return errors.New("stopped; nothing was saved")
	}
	r.Exit, r.Output = res.ExitCode, strings.TrimSpace(res.Stdout+"\n"+res.Stderr)
	if runErr != nil {
		r.Exit, r.Output = -1, r.Output+"\n"+runErr.Error()
	}
	after, err := c.st.AddReproduction(ctx, r)
	if err != nil {
		return err
	}
	what := fmt.Sprintf("finding %d: %s; its status is %s", f.ID, verdict(r.Exit), after.Status)
	switch r.Exit {
	case 1:
		fmt.Fprintln(c.out, what)
		return nil
	case 0:
		return exitWith{errors.New(what), 1}
	}
	what += ". The command has to exit 1 if the problem is there and 0 if not"
	if r.Output = strings.TrimSpace(r.Output); r.Output != "" {
		what += ":\n" + displayText(truncate(c.st.Secrets.Redact(r.Output), 2000))
	}
	return exitWith{errors.New(what), 2}
}

// decide records the operator's opinion. Whoever wrote or reviewed the code
// must not settle what is wrong with it.
func (c *findings) decide(ctx context.Context, name, status string, args []string) error {
	if err := operatorOnly("finding " + name); err != nil {
		return err
	}
	fs := newFlags("finding " + name)
	reason := fs.String("reason", "", "why")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	f, err := c.one(ctx, pos, name+" <id> [-reason TEXT]")
	if err != nil {
		return err
	}
	if f, err = c.st.DecideFinding(ctx, f.ID, status, *reason); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "finding %d is %s\n", f.ID, f.Status)
	return nil
}

func readReviews(ctx context.Context, st *store.Store, run string, bySeq map[int]work) error {
	reports, err := st.Reports(ctx, run, "")
	if err != nil || len(reports) == 0 {
		return err
	}
	for _, r := range reports {
		w := bySeq[r.Seq]
		w.step, w.reports = r.Step, append(w.reports, r)
		bySeq[r.Seq] = w
	}
	list, err := st.Findings(ctx, store.FindingFilter{Run: run})
	for _, f := range list {
		w := bySeq[f.Seq]
		w.findings = append(w.findings, f)
		bySeq[f.Seq] = w
	}
	return err
}

// showReviews sums up a review step for mola show.
func (w work) showReviews(line func(what, detail string)) {
	for _, r := range w.reports {
		if !r.Complete {
			line("review: "+branchName(r.Branch)+r.Agent+" · incomplete, so it says nothing about the code", r.Detail)
			continue
		}
		n := 0
		for _, f := range w.findings {
			if f.Branch == r.Branch {
				n++
			}
		}
		line(fmt.Sprintf("review: %s%s · %s · %s", branchName(r.Branch), r.Agent, r.Verdict, count(n, "finding")), r.Summary)
	}
	for _, f := range w.findings {
		line(fmt.Sprintf("finding %d: %s · %s · %s · %s", f.ID, f.Severity, f.Status, f.Location(), f.Title), "")
	}
}
